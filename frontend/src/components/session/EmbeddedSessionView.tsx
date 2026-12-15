import React, {
  useEffect,
  useRef,
  useMemo,
  useCallback,
  forwardRef,
  useImperativeHandle,
  useState,
  type ReactNode,
} from "react";
import Box from "@mui/material/Box";
import Typography from "@mui/material/Typography";
import CircularProgress from "@mui/material/CircularProgress";
import Button from "@mui/material/Button";
import ExpandLessIcon from "@mui/icons-material/ExpandLess";
import ExpandMoreIcon from "@mui/icons-material/ExpandMore";
import KeyboardDoubleArrowDownIcon from "@mui/icons-material/KeyboardDoubleArrowDown";
import { useQueryClient } from "@tanstack/react-query";
import {
  AUTO_SCROLL_NEAR_BOTTOM_PX,
} from "../../hooks/useAutoScrollPreference";

// Number of interactions to render initially (and per "load more" click).
// Keep this low — long-running agent sessions can have interactions with
// hundreds of entries, each rendered as a Markdown component.
const INTERACTIONS_TO_RENDER = 5;
// Identifies a polled page by its turns and their last update.
const pageSignature = (page: readonly TypesInteraction[]) =>
  page.map((interaction) => `${interaction.id}@${interaction.updated}:${interaction.state}`).join(",");

// Page size for fetching turns that landed between two polls.
const GAP_PAGE_SIZE = 50;

// Keys that scroll the transcript without producing a wheel or pointer event.
const SCROLL_KEYS = new Set([
  "ArrowUp",
  "ArrowDown",
  "PageUp",
  "PageDown",
  "Home",
  "End",
  " ",
]);

// How long after a pointer release touch momentum may still be scrolling.
const POINTER_SCROLL_SETTLE_MS = 400;

// How close to the bottom (in px) the user must scroll to resume follow mode.
// Deliberately much tighter than AUTO_SCROLL_NEAR_BOTTOM_PX: a small upward
// nudge to start reading back must not land in a "resume" zone, or the next
// streamed chunk would yank the viewport back down.
const AT_BOTTOM_PX = 4;

import Interaction from "./Interaction";
import InteractionLiveStream from "./InteractionLiveStream";
import PausedBanner from "./PausedBanner";
import ForkBadge from "./ForkBadge";

import useAccount from "../../hooks/useAccount";
import useApi from "../../hooks/useApi";
import {
  useGetSession,
  useListSessionSteps,
  useListInteractions,
  GET_SESSION_QUERY_KEY,
  LIST_INTERACTIONS_QUERY_KEY,
} from "../../services/sessionService";
import { useStreaming } from "../../contexts/streaming";
import { TypesInteraction, TypesInteractionState } from "../../api/api";
import { lastSuccessfulInteractionIndex } from "../../utils/interactionRecovery";
import useLightTheme from "../../hooks/useLightTheme";
import { SESSION_TYPE_TEXT } from "../../types";
import { getChatColors } from "./chatStyles";
import ChatTurnNavigator from "./ChatTurnNavigator";
import {
  ChatTurnNavigatorItem,
  compactChatTurnPreview,
  resolveChatTurnAssistantPreview,
} from "./ChatTurnNavigator.logic";
import { splitSystemPrefix } from "./CollapsibleSystemPrefix";
import { isSandboxOffline } from "../external-agent/sandboxState";
import { seedPromptIndex } from "./minimalChatLogic";
import {
  compareInteractions,
  connectsToHeld,
  mergeInteractions,
  nextOlderPage,
} from "../../utils/transcriptPaging";

interface EmbeddedSessionViewProps {
  sessionId: string;
  onScrollToBottom?: () => void;
  enableInteractionDebugCopy?: boolean;
  /**
   * Customer-facing mode: hide the session's opening prompt.
   *
   * The first turn of an agent session is not something the customer said — it
   * is the agent's briefing, sent as the session's first prompt, and it renders
   * as a user message like any other. On an embed that meant a candidate on the
   * job board was shown the entire system prompt, the tool list, and the
   * sandbox scaffolding (repository paths, the branch to push to) before they
   * had typed a word. The agent's REPLY to it is kept: that is the greeting.
   */
  minimal?: boolean;
  // False for an org bot instance, whose first interaction is the customer's
  // own message rather than a hidden briefing. Defaults to the spec-task shape.
  hasBriefingTurn?: boolean;
  /** Name shown above assistant replies in bot conversations. */
  assistantName?: string;
  /** Server-assigned bot portrait slot. */
  assistantPortraitIndex?: number;
  // Cards asking the user to act (agent questions, PR proposals), rendered
  // after the last message so any number of them scroll with the thread.
  trailingContent?: ReactNode;
  /** Receives the interactions currently loaded, oldest first. */
  onInteractionsChange?: (interactions: TypesInteraction[]) => void;
}

export interface EmbeddedSessionViewHandle {
  scrollToBottom: () => void;
}

/**
 * EmbeddedSessionView - session message thread viewer.
 *
 * Auto-scroll model:
 *
 *   - New content follows the viewport while it is at the bottom.
 *   - Any user-initiated upward scroll pauses follow mode immediately, even
 *     a few pixels from the bottom.
 *   - Scrolling back down to the bottom resumes follow mode automatically.
 *   - If content arrives while paused, a "Jump to latest" pill appears.
 */
const EmbeddedSessionView = forwardRef<
  EmbeddedSessionViewHandle,
  EmbeddedSessionViewProps
>(({ sessionId, onScrollToBottom, enableInteractionDebugCopy, minimal = false, hasBriefingTurn = true, assistantName, assistantPortraitIndex, trailingContent, onInteractionsChange }, ref) => {
  const account = useAccount();
  const api = useApi();
  const lightTheme = useLightTheme();
  const containerRef = useRef<HTMLDivElement>(null);
  const [scrollContainerEl, setScrollContainerEl] = useState<HTMLDivElement | null>(null);
  const setScrollContainerRef = useCallback((el: HTMLDivElement | null) => {
    containerRef.current = el;
    setScrollContainerEl(el);
  }, []);
  const queryClient = useQueryClient();
  const { NewInference } = useStreaming();

  // Whether content growth should keep the viewport pinned to the bottom.
  // This is derived from user scroll intent, not a persisted preference.
  // Layout changes can move the bottom without the user scrolling (notably
  // when RobustPromptInput expands to show its queue), so scroll position
  // alone is not sufficient to decide that follow mode should stop.
  const shouldFollowLatestRef = useRef(true);
  const isPointerScrollingRef = useRef(false);
  // scrollTop / scrollHeight seen by the previous scroll event, used to tell
  // scroll direction. scrollHeight is tracked because a content shrink clamps
  // scrollTop upward without any user input.
  const lastScrollTopRef = useRef(0);
  const lastScrollHeightRef = useRef(0);

  // True when new content has landed below a viewport that is away from the
  // latest message. Drives the "Jump to latest" pill.
  const [hasNewBelow, setHasNewBelow] = useState(false);

  // Last scrollHeight we wrote scrollTop to. Used to short-circuit
  // scrollToBottom() when nothing has actually grown since the last write —
  // otherwise InteractionLiveStream's onMessageUpdate (which fires on every
  // message/responseEntries reference change, throttled but ungated) would
  // trigger a redundant scroll write per polling interval and per WS update.
  const lastScrolledHeightRef = useRef(0);

  // Programmatic bottom-pin. Records the resulting scrollTop so the next
  // scroll event measures direction from where we actually put the viewport.
  const pinToBottom = useCallback((container: HTMLDivElement) => {
    container.scrollTop = container.scrollHeight;
    lastScrolledHeightRef.current = container.scrollHeight;
    lastScrollTopRef.current = container.scrollTop;
    lastScrollHeightRef.current = container.scrollHeight;
  }, []);

  // Every interaction fetched so far (polled newest page + older pages loaded
  // on demand), merged by id, oldest first. See utils/transcriptPaging.ts.
  const [heldInteractions, setHeldInteractions] = useState<TypesInteraction[]>([]);
  const [isLoadingOlder, setIsLoadingOlder] = useState(false);
  const [olderLoadFailed, setOlderLoadFailed] = useState(false);
  // Turns between the held transcript and the polled newest page could not be
  // fetched. Both are shown, split by a retry marker, so new replies still
  // appear while the gap stays open.
  const [gapLoadFailed, setGapLoadFailed] = useState(false);
  const [isBridging, setIsBridging] = useState(false);

  // Returns true if the viewport is "near enough" the bottom that we treat
  // it as caught up (used to hide the jump-to-latest pill).
  const isNearBottom = useCallback(() => {
    const container = containerRef.current;
    if (!container) return true;
    const { scrollTop, scrollHeight, clientHeight } = container;
    return scrollTop + clientHeight >= scrollHeight - AUTO_SCROLL_NEAR_BOTTOM_PX;
  }, []);

  // Follow mode resumes only when the viewport moves down to the true bottom.
  // Moving up pauses it while there is explicit user input; flex/layout
  // changes can also emit scroll events and must not be mistaken for user
  // navigation.
  const handleScroll = useCallback(() => {
    const container = containerRef.current;
    if (!container) return;

    const { scrollTop, scrollHeight, clientHeight } = container;
    const movedUp =
      scrollTop < lastScrollTopRef.current &&
      scrollHeight >= lastScrollHeightRef.current;
    lastScrollTopRef.current = scrollTop;
    lastScrollHeightRef.current = scrollHeight;

    if (movedUp) {
      if (isPointerScrollingRef.current) {
        shouldFollowLatestRef.current = false;
      }
    } else if (scrollTop + clientHeight >= scrollHeight - AT_BOTTOM_PX) {
      shouldFollowLatestRef.current = true;
      setHasNewBelow(false);
    }
  }, []);

  const handleWheel = useCallback((event: React.WheelEvent<HTMLDivElement>) => {
    if (event.deltaY < 0) {
      shouldFollowLatestRef.current = false;
    }
  }, []);

  const handlePointerDown = useCallback(() => {
    isPointerScrollingRef.current = true;
  }, []);

  const handlePointerUp = useCallback(() => {
    // Touch momentum keeps emitting scroll events after the finger lifts, so
    // hold the intent open long enough for the fling to be attributed to the
    // user rather than to a layout change.
    window.setTimeout(() => {
      isPointerScrollingRef.current = false;
    }, POINTER_SCROLL_SETTLE_MS);
  }, []);

  // Keyboard scrolling emits no wheel or pointer events, so without this the
  // viewport would snap back to the bottom as soon as new content arrived.
  const handleKeyDown = useCallback((event: React.KeyboardEvent<HTMLDivElement>) => {
    if (SCROLL_KEYS.has(event.key)) {
      isPointerScrollingRef.current = true;
    }
  }, []);

  // A keyup lost to window blur (focus leaving mid key-hold) would otherwise
  // leave the scroll-intent flag stuck on.
  useEffect(() => {
    const clearIntent = () => {
      isPointerScrollingRef.current = false;
    };
    window.addEventListener("blur", clearIntent);
    return () => window.removeEventListener("blur", clearIntent);
  }, []);

  // Scroll to bottom. `force` is used for initial mount, session changes, and
  // the jump-to-latest pill. Other callers only follow when the user is at the
  // bottom. Non-force calls also short-circuit when scrollHeight hasn't changed
  // since the last write.
  const scrollToBottom = useCallback(
    (force = false) => {
      const container = containerRef.current;
      if (!container) return;
      if (!force && !shouldFollowLatestRef.current) return;
      if (
        !force &&
        container.scrollHeight === lastScrolledHeightRef.current &&
        isNearBottom()
      ) return;
      pinToBottom(container);
      shouldFollowLatestRef.current = true;
      setHasNewBelow(false);
      onScrollToBottom?.();
    },
    [isNearBottom, onScrollToBottom, pinToBottom],
  );

  // Click handler for the jump-to-latest pill: jump and re-enable auto-scroll.
  const handleJumpToLatest = useCallback(() => {
    shouldFollowLatestRef.current = true;
    scrollToBottom(true);
  }, [scrollToBottom]);

  // Expose scrollToBottom via ref for parent components
  useImperativeHandle(
    ref,
    () => ({
      scrollToBottom,
    }),
    [scrollToBottom],
  );

  // Fetch session data with auto-refresh.
  // Always poll session metadata at 3s, regardless of WS state.
  //
  // Earlier this was gated on `!wsConnected` to avoid HTTP polls racing
  // with WS-delivered data — but the WS only delivers interaction-related
  // events. The session's own metadata (in particular
  // `config.external_agent_status`) is never broadcast over the WS, so
  // suppressing polling left that field stale, breaking the
  // `useSandboxState` hook used by `ExternalAgentDesktopViewer` to render
  // the "Starting Desktop..." spinner during boot. See incident
  // 2026-04-25 with ses_01kq0ba2708rawbsfqv2hyyxp2.
  //
  // We've also confirmed the original race concern is mitigated by
  // `streaming.tsx:296-308`, which explicitly preserves the existing
  // `config` when applying WS-delivered session updates. So polling can't
  // overwrite a fresher WS value because the WS never updates `config` in
  // the first place.
  const { data: sessionResponse, refetch: refetchSession, error: sessionError } = useGetSession(
    sessionId,
    {
      enabled: !!sessionId,
      // Stop polling once the session errors — a 403/404 won't fix itself
      // by re-asking every 3s, and the perpetual poll is what made a
      // forbidden session hang the view forever instead of showing why.
      refetchInterval: (query: any) => (query.state.error ? false : 3000),
      skipInteractions: true,
    },
  );

  const session = sessionResponse?.data;
  // HTTP status of a failed session fetch, if any. Drives the error state
  // below so a forbidden / missing session degrades gracefully instead of
  // spinning on "Loading session…" forever.
  const sessionErrorStatus = (sessionError as any)?.response?.status as number | undefined;

  // Whether this session's sandbox has stopped. Derived from the session we
  // already poll above rather than via useSandboxState, so we don't open a
  // second query against the same row with different parameters.
  const agentOffline = useMemo(
    () => isSandboxOffline(session?.config),
    [session?.config],
  );

  // Fetch paginated interactions (newest first via order=desc)
  // Page 0 = newest interactions, higher pages = older interactions.
  // Disabled once the session fetch has errored (403/404) — there's no
  // point polling interactions for a session we can't read, and leaving
  // it on kept 403ing every 3s in the background after the session poll
  // had already stopped.
  const { data: paginatedInteractionsResponse } = useListInteractions(
    sessionId,
    0, // Always fetch page 0 (newest) - older pages fetched on demand
    INTERACTIONS_TO_RENDER,
    'desc',
    { enabled: !!sessionId && !sessionErrorStatus, refetchInterval: 3000 }
  );
  const paginatedData = paginatedInteractionsResponse?.data;

  // Fetch session steps (also gated on a readable session — see above).
  const { data: sessionSteps } = useListSessionSteps(sessionId, {
    enabled: !!sessionId && !sessionErrorStatus,
  });

  // The inner content Box is observed by ResizeObserver so we only react
  // to *actual* content size changes, not every React re-render. Using a
  // state-mirrored callback ref (NOT a plain useRef) so the ResizeObserver
  // useEffect can re-run when the element actually mounts — necessary
  // because EmbeddedSessionView has early returns (loading state when
  // !session, empty state when no interactions) that render before the
  // JSX containing this ref. A plain useRef + stable-deps useEffect runs
  // once with `current === null` and never re-runs when the content
  // finally mounts; the callback-ref state flip forces the re-run.
  const [contentEl, setContentEl] = useState<HTMLDivElement | null>(null);
  const setContentRef = useCallback((el: HTMLDivElement | null) => {
    setContentEl(el);
  }, []);
  // Last observed content height. 0 until the first ResizeObserver callback.
  const lastContentHeightRef = useRef(0);
  // True once we've forced an initial scroll-to-bottom for this session.
  // Reset on session change.
  const hasInitiallyScrolled = useRef(false);

  // Keep a followed transcript pinned when its viewport changes height. The
  // composer queue is outside this scroll container, so opening it shrinks the
  // viewport without changing the transcript's scrollHeight.
  useEffect(() => {
    if (!scrollContainerEl) return;

    let previousHeight = scrollContainerEl.clientHeight;
    const observer = new ResizeObserver((entries) => {
      const nextHeight = entries[0]?.contentRect.height ?? scrollContainerEl.clientHeight;
      if (nextHeight === previousHeight) return;
      previousHeight = nextHeight;

      if (!shouldFollowLatestRef.current) return;
      pinToBottom(scrollContainerEl);
      setHasNewBelow(false);
    });

    observer.observe(scrollContainerEl);
    return () => observer.disconnect();
  }, [scrollContainerEl, pinToBottom]);

  // Reset state and clear stale cache when sessionId changes.
  const prevSessionIdRef = useRef(sessionId);
  useEffect(() => {
    if (sessionId !== prevSessionIdRef.current) {
      const oldSessionId = prevSessionIdRef.current;
      prevSessionIdRef.current = sessionId;

      hasInitiallyScrolled.current = false;
      lastContentHeightRef.current = 0;
      lastScrolledHeightRef.current = 0;
      lastScrollTopRef.current = 0;
      lastScrollHeightRef.current = 0;
      shouldFollowLatestRef.current = true;
      setHasNewBelow(false);
      setHeldInteractions([]);
      setOlderLoadFailed(false);
      setGapLoadFailed(false);

      if (oldSessionId) {
        queryClient.removeQueries({
          queryKey: GET_SESSION_QUERY_KEY(oldSessionId),
        });
        queryClient.removeQueries({
          queryKey: LIST_INTERACTIONS_QUERY_KEY(oldSessionId),
        });
      }
    }
  }, [sessionId, queryClient]);

  // Opening a session should land on the latest message regardless of the
  // previous session's scroll position.
  useEffect(() => {
    if (
      paginatedData?.interactions &&
      paginatedData.interactions.length > 0 &&
      !hasInitiallyScrolled.current
    ) {
      hasInitiallyScrolled.current = true;
      // setTimeout (vs RAF) gives markdown / code highlighting time to render
      // so the scroll lands on truly-final content.
      setTimeout(() => {
        scrollToBottom(true);
      }, 100);
    }
  }, [paginatedData?.interactions?.length, scrollToBottom]);

  // ResizeObserver-driven auto-scroll: only fires when the content's actual
  // size changes. Renders that don't grow content (e.g., the 3s React Query
  // poll returning identical data) do no scroll work at all.
  //
  // The dep array includes `contentEl` so the effect re-runs when the
  // content element first mounts after a loading-state early return.
  useEffect(() => {
    const container = containerRef.current;
    if (!container || !contentEl) return;

    const observer = new ResizeObserver((entries) => {
      const newHeight = entries[0]?.contentRect.height ?? 0;
      const prevHeight = lastContentHeightRef.current;
      lastContentHeightRef.current = newHeight;

      // First measurement after mount/session-reset: just record it. The
      // initial-scroll effect handles getting us to the bottom.
      if (prevHeight === 0) return;
      // Only react to growth; shrinking (e.g., a tool call collapsing) shouldn't
      // yank the viewport.
      if (newHeight <= prevHeight) return;

      // Disclosure bodies grow below their clicked header. Do not treat that
      // operator action as new chat output and yank the viewport to the bottom.
      if (container.dataset.preserveDisclosureExpansion === "true") {
        delete container.dataset.preserveDisclosureExpansion;
        return;
      }

      if (shouldFollowLatestRef.current) {
        pinToBottom(container);
        shouldFollowLatestRef.current = true;
        setHasNewBelow(false);
      } else if (
        container.scrollHeight - container.scrollTop - container.clientHeight >
        AT_BOTTOM_PX
      ) {
        // Only when there is actually content below the viewport: a
        // not-yet-scrollable transcript can be paused (wheel-up) while the
        // user is visually at the bottom, and no scroll event would clear it.
        setHasNewBelow(true);
      }
    });

    observer.observe(contentEl);
    return () => observer.disconnect();
  }, [contentEl, pinToBottom]);

  // Reload session handler
  const handleReloadSession = useCallback(async () => {
    await refetchSession();
    return session;
  }, [refetchSession, session]);

  // Regenerate handler
  const handleRegenerate = useCallback(
    async (interactionID: string, message: string) => {
      if (!session) return;

      await NewInference({
        message: message,
        sessionId: sessionId,
        type: SESSION_TYPE_TEXT,
      });

      scrollToBottom();
    },
    [session, sessionId, NewInference, scrollToBottom],
  );

  // Fold each poll of the newest page into the held transcript so turns that
  // scroll out of the live window stay on screen. A new generation (fork,
  // regenerate) starts over. When more turns landed between two polls than
  // fit on the page, the poll no longer overlaps what is held: fetch the pages
  // in between before merging, so the transcript never shows a gap.
  const generationId = session?.generation_id;
  const heldGenerationRef = useRef(generationId);
  const heldRef = useRef(heldInteractions);
  heldRef.current = heldInteractions;
  const bridgingRef = useRef(false);
  // The newest page a gap fetch last failed for. Polls retry only once that
  // page changes, so re-renders of the same data don't re-request in a loop.
  const failedBridgePageRef = useRef<string | null>(null);
  const currentSessionIdRef = useRef(sessionId);
  currentSessionIdRef.current = sessionId;
  const bridgeGap = useCallback(async (newestPage: TypesInteraction[]) => {
    if (bridgingRef.current) return;
    bridgingRef.current = true;
    setIsBridging(true);
    const bridgeSessionId = sessionId;
    let bridged = mergeInteractions([], newestPage);
    try {
      // Page back until the rows meet what is held. Turns arriving mid-walk
      // only shift rows to later offsets, so pages overlap but never skip.
      // The walk ends at the transcript's start, so held is replaced only
      // when none of it is in the session any more.
      for (let page = 0; ; page++) {
        if (currentSessionIdRef.current !== bridgeSessionId) return;
        const response = await api.getApiClient().v1SessionsInteractionsDetail(bridgeSessionId, {
          page,
          per_page: GAP_PAGE_SIZE,
          order: 'desc',
        });
        const rows = response.data?.interactions || [];
        bridged = mergeInteractions(bridged, rows);
        if (rows.length < GAP_PAGE_SIZE || connectsToHeld(heldRef.current, rows)) break;
      }
    } catch {
      // Show the newest turns below a retry marker; the next poll or the
      // marker's Retry tries again.
      if (currentSessionIdRef.current === bridgeSessionId) {
        failedBridgePageRef.current = pageSignature(newestPage);
        setGapLoadFailed(true);
      }
      return;
    } finally {
      bridgingRef.current = false;
      setIsBridging(false);
    }
    if (currentSessionIdRef.current !== bridgeSessionId) return;
    failedBridgePageRef.current = null;
    setGapLoadFailed(false);
    setHeldInteractions((held) => {
      if (!connectsToHeld(held, bridged)) return bridged;
      // A bridge page can reach past the oldest held turn; adding those
      // would grow the history above the reader without them asking.
      const oldestHeld = held[0];
      return mergeInteractions(
        held,
        oldestHeld ? bridged.filter((row) => compareInteractions(row, oldestHeld) >= 0) : bridged,
      );
    });
  }, [api, sessionId]);

  useEffect(() => {
    const newestPage = paginatedData?.interactions;
    if (!newestPage) return;
    if (heldGenerationRef.current !== generationId) {
      heldGenerationRef.current = generationId;
      setGapLoadFailed(false);
      setHeldInteractions(mergeInteractions([], newestPage));
      return;
    }
    if (connectsToHeld(heldRef.current, newestPage)) {
      setGapLoadFailed(false);
      setHeldInteractions((held) => mergeInteractions(held, newestPage));
      return;
    }
    if (failedBridgePageRef.current === pageSignature(newestPage)) return;
    void bridgeGap(newestPage);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [paginatedData?.interactions, generationId]);

  const newestPage = paginatedData?.interactions;
  const gapOpen =
    heldInteractions.length > 0 && !connectsToHeld(heldInteractions, newestPage || []);
  // While a gap is first being fetched, keep showing what is held rather than
  // the newest page with a hole above it. If fetching it failed, show both.
  const visibleInteractions = useMemo(() => {
    if (gapOpen && !gapLoadFailed) return heldInteractions;
    return mergeInteractions(heldInteractions, newestPage || []);
  }, [heldInteractions, newestPage, gapOpen, gapLoadFailed]);
  const gapAfterId =
    gapOpen && gapLoadFailed ? heldInteractions[heldInteractions.length - 1]?.id : undefined;

  useEffect(() => {
    onInteractionsChange?.(visibleInteractions);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [visibleInteractions]);

  // Offsets shift as new turns arrive, so ask for the page containing the
  // first interaction older than everything held; overlap is deduped by id.
  const handleLoadOlder = useCallback(async () => {
    const container = containerRef.current;
    if (!container || isLoadingOlder) return;

    const prevScrollHeight = container.scrollHeight;
    const prevScrollTop = container.scrollTop;

    setIsLoadingOlder(true);
    setOlderLoadFailed(false);
    try {
      const response = await api.getApiClient().v1SessionsInteractionsDetail(sessionId, {
        page: nextOlderPage(visibleInteractions.length, INTERACTIONS_TO_RENDER),
        per_page: INTERACTIONS_TO_RENDER,
        order: 'desc',
      });
      const olderPage = response.data?.interactions || [];
      setHeldInteractions((held) => mergeInteractions(held, olderPage));
    } catch {
      setOlderLoadFailed(true);
      return;
    } finally {
      setIsLoadingOlder(false);
    }

    // Keep the message the user was reading in place.
    requestAnimationFrame(() => {
      if (containerRef.current) {
        const newScrollHeight = containerRef.current.scrollHeight;
        containerRef.current.scrollTop = prevScrollTop + newScrollHeight - prevScrollHeight;
      }
    });
  }, [api, sessionId, visibleInteractions.length, isLoadingOlder]);

  const navigatorItems = useMemo<ChatTurnNavigatorItem[]>(() => {
    return visibleInteractions.flatMap((interaction) => {
      if (!interaction.id || interaction.trigger === "fork_seed" || interaction.trigger === "fork_handoff" || interaction.trigger === "org_hire") return [];
      const contentText = interaction.prompt_message_content?.parts?.find(
        (part): part is { text: string } =>
          typeof part === "object" &&
          part !== null &&
          "text" in part &&
          typeof part.text === "string",
      )?.text;
      const rawUserText = interaction.display_message || interaction.prompt_message || contentText;
      const splitUserText = splitSystemPrefix(rawUserText || "");
      const userText = compactChatTurnPreview(
        splitUserText.prefix
          ? splitUserText.userText ||
            (splitUserText.kind === "approval"
              ? "Spec approved · Implementation instructions"
              : splitUserText.label || "Planning Instructions")
          : rawUserText,
      );
      if (!userText) return [];
      return [{
        id: interaction.id,
        userText,
        assistantText: resolveChatTurnAssistantPreview(
          interaction.response_message,
          interaction.response_entries as unknown as Array<{ type?: string; content?: string }>,
        ),
      }];
    });
  }, [visibleInteractions]);

  const totalInteractions = visibleInteractions.length;

  // Anything errored before the last clean completion has been overtaken by
  // work that succeeded afterwards; its alarm and Retry button are stale.
  const lastSuccessIndex = useMemo(
    () => lastSuccessfulInteractionIndex(visibleInteractions),
    [visibleInteractions],
  );

  const totalCount = paginatedData?.totalCount || 0;
  const hasOlderInteractions = totalInteractions < totalCount;
  // The session's opening prompt, or -1 when it is not on screen.
  const seedIndex = seedPromptIndex(minimal, hasOlderInteractions, hasBriefingTurn);
  const remainingOlderCount = Math.max(0, totalCount - totalInteractions);

  const isOwner = account.user?.id === session?.owner;

  const handleNavigateToTurn = useCallback((item: ChatTurnNavigatorItem) => {
    const container = containerRef.current;
    if (!container) return;
    const target = Array.from(
      container.querySelectorAll<HTMLElement>("[data-chat-turn]"),
    ).find((element) => element.dataset.chatTurn === item.id);
    if (!target) return;

    shouldFollowLatestRef.current = false;
    const viewport = container.getBoundingClientRect();
    const targetRect = target.getBoundingClientRect();
    container.scrollTo({
      top: container.scrollTop + targetRect.top - viewport.top - 24,
      behavior: "smooth",
    });
    const targetIndex = navigatorItems.findIndex((candidate) => candidate.id === item.id);
    setHasNewBelow(targetIndex >= 0 && targetIndex < navigatorItems.length - 1);
  }, [navigatorItems]);

  // Show loading state while fetching session
  // Error state — a failed session fetch (no data) degrades to a clear
  // message instead of a perpetual "Loading session…" spinner. The poll is
  // already stopped (refetchInterval returns false on error), so this is
  // terminal until the inputs change.
  if (!session && sessionErrorStatus) {
    const message =
      sessionErrorStatus === 403
        ? "You don't have access to this conversation."
        : sessionErrorStatus === 404
          ? "This conversation is no longer available."
          : "This conversation couldn't be loaded.";
    return (
      <Box
        sx={{
          flex: 1,
          display: "flex",
          alignItems: "center",
          justifyContent: "center",
          flexDirection: "column",
          gap: 1,
          p: 3,
          textAlign: "center",
        }}
      >
        <Typography variant="body2" color="text.secondary">
          {message}
        </Typography>
      </Box>
    );
  }

  if (!session) {
    return (
      <Box
        sx={{
          flex: 1,
          display: "flex",
          alignItems: "center",
          justifyContent: "center",
          flexDirection: "column",
          gap: 2,
        }}
      >
        <CircularProgress size={32} />
        <Typography variant="body2" color="text.secondary">
          Loading session...
        </Typography>
      </Box>
    );
  }

  // Show empty state if no interactions (check paginated data, not session.interactions)
  if (totalInteractions === 0 && !paginatedData?.interactions?.length) {
    return (
      <Box
        sx={{
          flex: 1,
          minHeight: 0,
          display: "flex",
          flexDirection: "column",
          overflowY: "auto",
          p: 2,
          gap: 2,
        }}
      >
        <Box sx={{ flex: 1, display: "flex", alignItems: "center", justifyContent: "center" }}>
          <Typography variant="body2" color="text.secondary">
            No messages yet. Send a message to start the conversation.
          </Typography>
        </Box>
        {/* Action cards (pending PR proposals, a completion request) are
            decisions, not history: they show even before the first message. */}
        {trailingContent}
      </Box>
    );
  }

  return (
    <Box
      sx={{
        flex: 1,
        minHeight: 0,
        minWidth: 0,
        width: "100%",
        position: "relative",
        display: "flex",
        flexDirection: "column",
        overflow: "hidden",
        backgroundColor: (theme) => getChatColors(theme).canvas,
      }}
    >
      {session && (
        <>
          <PausedBanner session={session} />
          {session.config?.parent_session_id && (
            <Box sx={{ px: 2, pt: 1.5, display: "flex", justifyContent: "flex-start" }}>
              <ForkBadge session={session} />
            </Box>
          )}
        </>
      )}
      <Box
        ref={setScrollContainerRef}
        data-session-scroll-container
        onScroll={handleScroll}
        onWheel={handleWheel}
        onKeyDown={handleKeyDown}
        onKeyUp={handlePointerUp}
        onPointerDown={handlePointerDown}
        onPointerUp={handlePointerUp}
        onPointerCancel={handlePointerUp}
        sx={{
          // Use height: 0 + flex: 1 to force this to be the scrollable container
          // Without height: 0, the container may expand to fit content on iOS
          height: 0,
          flex: 1,
          overflowY: "auto",
          overflowX: "hidden",
          display: "flex",
          flexDirection: "column",
          minHeight: 0,
          position: "relative",
          // Enable momentum scrolling on iOS
          WebkitOverflowScrolling: "touch",
          ...lightTheme.scrollbar,
        }}
      >
        <Box
          ref={setContentRef}
          sx={{
            width: "100%",
            maxWidth: 768,
            mx: "auto",
            pl: { xs: 1.5, sm: 2.5 },
            pr: { xs: 1.5, sm: 2.5 },
            "@media (pointer: fine)": {
              pl: 4.5,
            },
            py: 2.5,
            display: "flex",
            flexDirection: "column",
            gap: 2,
            // Ensure content can shrink on narrow screens
            minWidth: 0,
            boxSizing: "border-box",
          }}
        >
          {hasOlderInteractions && (
            <Button
              variant="text"
              size="small"
              startIcon={isLoadingOlder ? <CircularProgress size={16} /> : <ExpandLessIcon />}
              onClick={handleLoadOlder}
              disabled={isLoadingOlder || gapOpen}
              sx={{
                alignSelf: "center",
                color: "text.secondary",
                textTransform: "none",
                mb: 1,
              }}
            >
              {isLoadingOlder
                ? "Loading..."
                : olderLoadFailed
                  ? "Couldn't load older messages. Retry"
                  : `Show ${remainingOlderCount} older messages`}
            </Button>
          )}
          {visibleInteractions.map((interaction, index) => {
            const isLastInteraction = index === totalInteractions - 1;
            const isLive =
              isLastInteraction &&
              interaction.state === TypesInteractionState.InteractionStateWaiting;
            return (
              <React.Fragment key={interaction.id}>
                <Interaction
                  serverConfig={account.serverConfig}
                  interaction={interaction}
                  nextInteraction={visibleInteractions[index + 1]}
                  recoveredLater={index < lastSuccessIndex}
                  session={session}
                  highlightAllFiles={false}
                  onReloadSession={handleReloadSession}
                  onRegenerate={handleRegenerate}
                  isLastInteraction={isLastInteraction}
                  isOwner={isOwner}
                  isAdmin={account.admin}
                  scrollToBottom={scrollToBottom}
                  session_id={sessionId}
                  sessionSteps={sessionSteps?.data || []}
                  enableDebugCopy={enableInteractionDebugCopy}
                  hidePrompt={index === seedIndex}
                  assistantName={assistantName}
                  assistantPortraitIndex={assistantPortraitIndex}
                >
                  {/* Every viewer who may read the session sees the reply stream
                      in, with its spinner — not just the owner. The server
                      already authorized them, and streaming.tsx subscribes them
                      to the owner's updates; without this they saw the reply
                      arrive in jumps on each poll, with no sign of activity. */}
                  {isLive && (
                    <InteractionLiveStream
                      session_id={sessionId}
                      interaction={interaction}
                      session={session}
                      agentOffline={agentOffline}
                      serverConfig={account.serverConfig}
                      onMessageUpdate={scrollToBottom}
                    />
                  )}
                </Interaction>
                {interaction.id === gapAfterId && (
                  <Button
                    variant="text"
                    size="small"
                    startIcon={isBridging ? <CircularProgress size={16} /> : <ExpandMoreIcon />}
                    onClick={() => newestPage && void bridgeGap(newestPage)}
                    disabled={isBridging}
                    sx={{ alignSelf: "center", color: "text.secondary", textTransform: "none" }}
                  >
                    {isBridging ? "Loading..." : "Some messages couldn't load. Retry"}
                  </Button>
                )}
              </React.Fragment>
            );
          })}
          {trailingContent}
        </Box>
      </Box>

      {/* The turn navigator's dash/tick markers read as a stray glyph in the
          customer-facing minimal embed, so it is only shown in the full app. */}
      {!minimal && (
        <ChatTurnNavigator
          items={navigatorItems}
          scrollContainer={scrollContainerEl}
          onSelect={handleNavigateToTurn}
        />
      )}

      {/* Jump-to-latest pill (bottom-center, only when content arrived while
          the user was reading above the latest message) */}
      {hasNewBelow && (
        <Button
          variant="contained"
          size="small"
          startIcon={<KeyboardDoubleArrowDownIcon />}
          onClick={handleJumpToLatest}
          sx={{
            position: "absolute",
            bottom: 12,
            left: "50%",
            transform: "translateX(-50%)",
            zIndex: 3,
            textTransform: "none",
            borderRadius: 999,
            px: 1.5,
            py: 0.65,
            minHeight: 32,
            fontWeight: 600,
            backgroundColor: lightTheme.isDark ? "#000000" : "#ffffff",
            color: lightTheme.isDark ? "#ffffff" : "#111111",
            border: `1px solid ${lightTheme.isDark ? "rgba(255,255,255,0.72)" : "rgba(0,0,0,0.62)"}`,
            boxShadow: lightTheme.isDark
              ? "0 2px 10px rgba(0,0,0,0.45)"
              : "0 2px 10px rgba(0,0,0,0.18)",
            "&:hover": {
              backgroundColor: lightTheme.isDark ? "#111111" : "#f3f3f3",
              borderColor: lightTheme.isDark ? "#ffffff" : "#000000",
              boxShadow: lightTheme.isDark
                ? "0 3px 12px rgba(0,0,0,0.55)"
                : "0 3px 12px rgba(0,0,0,0.24)",
            },
          }}
        >
          Jump to latest
        </Button>
      )}
    </Box>
  );
});

export default EmbeddedSessionView;
