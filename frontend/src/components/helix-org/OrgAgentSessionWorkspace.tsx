// OrgAgentSessionWorkspace is the bot-session counterpart of the spec task
// detail page: chat on the left, and on the right the same view toolbar and
// surfaces a task has — desktop stream, reverse-tunnel browser, diff, files,
// details — plus the terminal drawer. Every surface is keyed by the session
// id (the container is session-backed), so nothing here needs a spec task.
//
// `children` is the chat (rendered by pages/Session.tsx). `bot` is optional:
// without it the workspace degrades to a plain session viewer, which is what
// non-org external-agent sessions get.

import { FC, lazy, ReactNode, Suspense, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import Box from '@mui/material/Box'
import Alert from '@mui/material/Alert'
import Button from '@mui/material/Button'
import Typography from '@mui/material/Typography'
import {
  Group as PanelGroup,
  Panel,
  Separator as PanelResizeHandle,
} from 'react-resizable-panels'
import type { PanelImperativeHandle } from 'react-resizable-panels'

import useIsBigScreen from '../../hooks/useIsBigScreen'
import useLightTheme from '../../hooks/useLightTheme'
import { loadPanelLayout, savePanelLayout } from '../../lib/panelLayoutStorage'
import { BotDTO, useSetBotKeepAlive } from '../../services/helixOrgService'
import {
  ACTIONABLE_PR_PROPOSAL_STATUSES,
  PRProposalOwner,
  proposalsToReveal,
  usePRProposals,
} from '../../services/specTaskPRProposalService'
import PRProposalCard from '../tasks/PRProposalCard'
import { ActionCardCollapseScope } from '../session/actionCardCollapse'
import { TypesInteraction, TypesSandboxRuntime } from '../../api/api'
import ExternalAgentDesktopViewer from '../external-agent/ExternalAgentDesktopViewer'
import SubagentsPanel from '../session/SubagentsPanel'
import DiffViewer from '../tasks/DiffViewer'
import SandboxBrowser from '../tasks/SandboxBrowser'
import SandboxStatusIndicator, { SandboxIndicatorState } from '../tasks/SandboxStatusIndicator'
import SpecTaskViewToolbar, { TaskView, WorkspaceLayout } from '../tasks/SpecTaskViewToolbar'
import WorkspaceLayoutMenu from '../tasks/WorkspaceLayoutMenu'
import TaskSessionPlaceholder from '../tasks/TaskSessionPlaceholder'
import OrgAgentSettingsPane from './OrgAgentSettingsPane'
import SessionUsagePanel from '../usage/SessionUsagePanel'
import BotPortrait from './BotPortrait'
import BotProfile, { botSandboxIndicatorState } from './BotProfile'

const SpecTaskTerminalDrawer = lazy(() => import('../tasks/SpecTaskTerminalDrawer'))

export interface OrgAgentSessionWorkspaceProps {
  sessionId: string
  organizationId: string
  bot?: BotDTO
  onStart?: () => void
  onStop?: () => void
  onRestart?: () => void
  lifecycleBusy?: boolean
  /**
   * The session's own sandbox, for sessions without a bot (bot instances).
   * Drives the headless layout and the Start/Stop controls in place of the
   * bot's status.
   */
  sessionSandbox?: { runtime?: string; state: SandboxIndicatorState }
  /**
   * The bot a bot instance belongs to. Only the Settings view uses it; the
   * instance's own sandbox (sessionSandbox) drives everything else.
   */
  instanceOf?: BotDTO
  /** The session's interactions, for the Agents (subagents) view. */
  subagentInteractions?: readonly TypesInteraction[]
  /** Terminal "copy to chat" lands here; the parent appends it to the composer. */
  onAppendToChat?: (text: string) => void
  /** AgentChat owns this state because it knows whether the thread is empty. */
  expandedBotProfile?: boolean
  children: ReactNode
}

const VIEW_STORAGE_PREFIX = 'helix.orgAgentSession.view.'
const TERMINAL_STORAGE_PREFIX = 'helix.orgAgentSession.terminal.'
const CONTENT_COLLAPSED_STORAGE_PREFIX = 'helix.orgAgentSession.contentCollapsed.'
const CHAT_COLLAPSED_STORAGE_PREFIX = 'helix.orgAgentSession.chatCollapsed.'
const TERMINAL_OPEN_STORAGE_PREFIX = 'helix.orgAgentSession.terminalOpen.'
const DEFAULT_TERMINAL_HEIGHT = 280
const VALID_VIEWS: TaskView[] = ['chat', 'desktop', 'browser', 'changes', 'files', 'agents', 'usage', 'details']

const loadView = (key: string): TaskView | null => {
  if (!key) return null
  try {
    const raw = localStorage.getItem(key)
    return raw && (VALID_VIEWS as string[]).includes(raw) ? (raw as TaskView) : null
  } catch {
    return null
  }
}

const loadTerminalHeight = (key: string): number => {
  if (!key) return DEFAULT_TERMINAL_HEIGHT
  try {
    const raw = parseInt(localStorage.getItem(key) ?? '', 10)
    return Number.isFinite(raw) && raw > 0 ? raw : DEFAULT_TERMINAL_HEIGHT
  } catch {
    return DEFAULT_TERMINAL_HEIGHT
  }
}

const loadStoredBoolean = (key: string): boolean => {
  if (!key) return false
  try { return localStorage.getItem(key) === 'true' } catch { return false }
}

const saveStoredBoolean = (key: string, value: boolean): void => {
  if (!key) return
  try { localStorage.setItem(key, String(value)) } catch { /* storage unavailable */ }
}

const OrgAgentSessionWorkspaceContent: FC<OrgAgentSessionWorkspaceProps> = ({
  sessionId,
  organizationId,
  bot,
  onStart,
  onStop,
  onRestart,
  lifecycleBusy = false,
  sessionSandbox,
  instanceOf,
  subagentInteractions,
  onAppendToChat,
  expandedBotProfile = false,
  children,
}) => {
  const isBigScreen = useIsBigScreen()
  const lightTheme = useLightTheme()
  const panelIds = ['org-agent-session-chat', 'org-agent-session-desktop'] as const
  const layoutKey = organizationId ? `helix.orgAgentSession.layout.${organizationId}` : ''
  const viewKey = organizationId ? `${VIEW_STORAGE_PREFIX}${organizationId}` : ''
  const terminalKey = organizationId ? `${TERMINAL_STORAGE_PREFIX}${organizationId}` : ''
  const contentCollapsedKey = organizationId ? `${CONTENT_COLLAPSED_STORAGE_PREFIX}${organizationId}` : ''
  const chatCollapsedKey = organizationId ? `${CHAT_COLLAPSED_STORAGE_PREFIX}${organizationId}` : ''
  const terminalOpenKey = organizationId ? `${TERMINAL_OPEN_STORAGE_PREFIX}${organizationId}` : ''
  const savedLayout = loadPanelLayout(layoutKey, panelIds)
  const lastExpandedContentSizeRef = useRef(savedLayout?.['org-agent-session-desktop'] ?? 50)
  const contentPanelRef = useRef<PanelImperativeHandle>(null)
  const collapseContentAfterSplitRef = useRef(false)
  const dividerColor = lightTheme.isLight ? 'rgba(0,0,0,0.08)' : 'rgba(255,255,255,0.08)'

  const isHeadless = (bot ? bot.effective_sandbox_runtime : sessionSandbox?.runtime) === TypesSandboxRuntime.SandboxRuntimeHeadlessUbuntu
  const indicatorState = bot || !sessionSandbox ? botSandboxIndicatorState(bot) : sessionSandbox.state
  const hasLifecycle = !!bot || !!sessionSandbox
  const desktopRunning = indicatorState === 'running'
  const starting = indicatorState === 'starting'
  const botName = bot?.name || bot?.id || 'Helix bot'
  const defaultView: TaskView = isHeadless ? 'changes' : 'desktop'

  const setKeepAlive = useSetBotKeepAlive(organizationId)
  // A bot opens pull requests (e.g. to its own playbook) only through
  // proposals a person approves; the ones awaiting a decision or a retry sit
  // above the chat, exactly as on a spec task.
  const proposalOwner: PRProposalOwner | undefined = bot?.id && organizationId
    ? { kind: 'bot', orgId: organizationId, botId: bot.id }
    : undefined
  const { data: prProposals } = usePRProposals(proposalOwner)
  const actionablePRProposals = (prProposals ?? []).filter((p) =>
    ACTIONABLE_PR_PROPOSAL_STATUSES.has(p.status ?? ''),
  )
  const [view, setView] = useState<TaskView>(() => loadView(viewKey) ?? defaultView)
  const [terminalOpen, setTerminalOpen] = useState(() => loadStoredBoolean(terminalOpenKey))
  const [terminalHeight, setTerminalHeight] = useState(() => loadTerminalHeight(terminalKey))
  const [chatCollapsed, setChatCollapsed] = useState(() => loadStoredBoolean(chatCollapsedKey))
  const [contentCollapsed, setContentCollapsed] = useState(() => loadStoredBoolean(contentCollapsedKey))

  const updateChatCollapsed = useCallback((collapsed: boolean) => {
    setChatCollapsed(collapsed)
    saveStoredBoolean(chatCollapsedKey, collapsed)
  }, [chatCollapsedKey])

  const updateContentCollapsed = useCallback((collapsed: boolean) => {
    setContentCollapsed(collapsed)
    saveStoredBoolean(contentCollapsedKey, collapsed)
  }, [contentCollapsedKey])

  const updateTerminalOpen = useCallback((open: boolean) => {
    setTerminalOpen(open)
    saveStoredBoolean(terminalOpenKey, open)
  }, [terminalOpenKey])

  // A proposal waiting on the user is only visible beside the chat, so show
  // the chat once per new proposal — not on every poll, so a user who hides
  // it again is not fought.
  const revealedProposalIdsRef = useRef<Set<string>>(new Set())
  const proposalsToRevealKey = proposalsToReveal(prProposals ?? [], revealedProposalIdsRef.current).join(',')
  useEffect(() => {
    if (!proposalsToRevealKey) return
    proposalsToRevealKey.split(',').forEach((id) => revealedProposalIdsRef.current.add(id))
    if (isBigScreen) {
      updateChatCollapsed(false)
    } else {
      setView('chat')
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [proposalsToRevealKey])

  // A headless bot has no desktop; if the stored view is desktop, fall back.
  // On a big screen chat has its own panel, so "chat" as a right-panel view
  // falls through to the default surface too.
  useEffect(() => {
    if (isHeadless && view === 'desktop') setView('changes')
    if (isBigScreen && view === 'chat') setView(defaultView)
  }, [isHeadless, isBigScreen, view, defaultView])

  const handleViewChange = useCallback((next: TaskView | null) => {
    if (!next) return
    setView(next)
    if (viewKey) {
      try { localStorage.setItem(viewKey, next) } catch { /* storage unavailable */ }
    }
  }, [viewKey])

  const handleTerminalHeight = useCallback((height: number) => {
    setTerminalHeight(height)
    if (terminalKey) {
      try { localStorage.setItem(terminalKey, String(height)) } catch { /* storage unavailable */ }
    }
  }, [terminalKey])

  const collapseContentPanel = useCallback(() => {
    if (chatCollapsed) {
      collapseContentAfterSplitRef.current = true
      updateContentCollapsed(true)
      updateChatCollapsed(false)
      return
    }
    const currentSize = contentPanelRef.current?.getSize().asPercentage
    if (currentSize && currentSize > 0) {
      lastExpandedContentSizeRef.current = currentSize
    }
    contentPanelRef.current?.collapse()
    updateContentCollapsed(true)
  }, [chatCollapsed, updateChatCollapsed, updateContentCollapsed])

  const showContentPanel = useCallback(() => {
    const panel = contentPanelRef.current
    if (!panel) return
    const restoredSize = lastExpandedContentSizeRef.current || 50
    panel.expand()
    panel.resize(`${restoredSize}%`)
    updateContentCollapsed(false)
  }, [updateContentCollapsed])

  // Same three modes, same control, as the task workspace.
  const workspaceLayout: WorkspaceLayout = contentCollapsed ? 'chat' : chatCollapsed ? 'task' : 'split'
  const handleWorkspaceLayoutChange = (layout: WorkspaceLayout) => {
    if (layout === workspaceLayout) return
    if (layout === 'chat') {
      collapseContentPanel()
      return
    }
    if (layout === 'task') {
      collapseContentAfterSplitRef.current = false
      updateContentCollapsed(false)
      updateChatCollapsed(true)
      if (view === 'chat') handleViewChange(defaultView)
      return
    }
    if (chatCollapsed) {
      updateChatCollapsed(false)
      return
    }
    showContentPanel()
  }

  const toolbar = () => (
    <SpecTaskViewToolbar
      currentView={view}
      onViewChange={handleViewChange}
      hasSession={!!sessionId}
      showChatTab={!isBigScreen}
      showDesktop={!isHeadless}
      onToggleTerminal={() => updateTerminalOpen(!terminalOpen)}
      terminalOpen={terminalOpen}
      showStart={hasLifecycle && !!onStart && !desktopRunning && !starting}
      onStart={onStart}
      startBusy={lifecycleBusy}
      showStop={hasLifecycle && !!onStop && desktopRunning}
      onStop={onStop}
      stopBusy={lifecycleBusy}
      showRestart={!!bot && !!onRestart}
      onRestart={onRestart}
      restartBusy={lifecycleBusy}
      showKeepAlive={!!bot}
      keepAlive={!!bot?.keep_alive}
      onToggleKeepAlive={bot?.id ? () => setKeepAlive.mutate({ botId: bot.id!, keepAlive: !bot.keep_alive }) : undefined}
      keepAliveBusy={setKeepAlive.isPending}
      showUsage
      detailsLabel="Settings"
      // A bot's profile header already shows its status beside the chat.
      statusIndicator={hasLifecycle && (!bot || chatCollapsed || (!isBigScreen && view !== 'chat'))
        ? <SandboxStatusIndicator state={indicatorState} />
        : undefined}
      {...(isBigScreen ? { workspaceLayout, onWorkspaceLayoutChange: handleWorkspaceLayoutChange } : {})}
    />
  )

  const stoppedPlaceholder = (title: string, description: string) => (
    <TaskSessionPlaceholder
      tone="paused"
      title={title}
      description={description}
      detail={bot?.sandbox_status_message}
      onStart={onStart}
      starting={starting || lifecycleBusy}
    />
  )

  const surface = useMemo(() => {
    switch (view) {
      case 'chat':
        return children
      case 'browser':
        return desktopRunning
          ? <SandboxBrowser sessionId={sessionId} />
          : stoppedPlaceholder('Sandbox not running', 'Start the agent to preview a localhost web app from its sandbox.')
      case 'changes':
      case 'files':
        return (
          <DiffViewer
            sessionId={sessionId}
            pollInterval={3000}
            primarySurface={view}
            onPrimarySurfaceChange={handleViewChange}
            onStartDesktop={onStart}
            desktopRunning={desktopRunning}
            isDesktopStarting={starting || lifecycleBusy}
            desktopUnavailableDetail={bot?.sandbox_status_message}
          />
        )
      case 'usage':
        return <SessionUsagePanel sessionId={sessionId} />
      case 'details':
        if (bot) {
          return <OrgAgentSettingsPane bot={bot} sessionId={sessionId} organizationId={organizationId} indicatorState={indicatorState} />
        }
        return instanceOf
          ? (
            <OrgAgentSettingsPane
              bot={instanceOf}
              sessionId={sessionId}
              organizationId={organizationId}
              indicatorState={indicatorState}
              instance={{ runtime: sessionSandbox?.runtime }}
            />
          )
          : null
      case 'desktop':
      default:
        if (isHeadless) {
          return stoppedPlaceholder('Headless sandbox', 'This agent runs without a desktop. Use Diff, Files, Browser or the terminal.')
        }
        return (
          <ExternalAgentDesktopViewer
            sessionId={sessionId}
            sandboxId={sessionId}
            mode="stream"
            sessionLabel={bot ? 'bot' : undefined}
          />
        )
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [view, sessionId, organizationId, desktopRunning, starting, lifecycleBusy, isHeadless, indicatorState, bot?.sandbox_status_message, bot?.sandbox_id, bot?.sandbox_status, bot?.restart_required, bot?.effective_sandbox_runtime, bot?.effective_sandbox_resource_overrides?.vcpus, bot?.effective_sandbox_resource_overrides?.memory_mb, bot?.project_id, bot?.name, instanceOf?.id, instanceOf?.name, instanceOf?.project_id, instanceOf?.legacy_app_id, instanceOf?.effective_sandbox_resource_overrides?.vcpus, instanceOf?.effective_sandbox_resource_overrides?.memory_mb, instanceOf?.sandbox_resource_overrides?.vcpus, sessionSandbox?.runtime, children])

  const prProposalCards = proposalOwner && actionablePRProposals.length > 0 ? (
    <Box sx={{ flexShrink: 0, maxHeight: '45%', overflow: 'auto', px: 1, pt: 1, borderBottom: `1px solid ${dividerColor}` }}>
      {actionablePRProposals.map((proposal) => (
        <PRProposalCard key={proposal.id} owner={proposalOwner} proposal={proposal} />
      ))}
    </Box>
  ) : null

  // Outside the memo: the Agents view follows the streaming interactions,
  // which are not a primitive dependency.
  const shownSurface = view === 'agents'
    ? <SubagentsPanel interactions={subagentInteractions ?? []} />
    : view === 'chat' && prProposalCards
      ? (
        <Box sx={{ height: '100%', minHeight: 0, display: 'flex', flexDirection: 'column' }}>
          {prProposalCards}
          <Box sx={{ flex: 1, minHeight: 0 }}>{surface}</Box>
        </Box>
      )
      : surface

  const content = (singlePanel = false) => (
    <Box sx={{ height: '100%', minHeight: 0, minWidth: 0, display: 'flex', flexDirection: 'column', overflow: 'hidden' }}>
      {/* Only when the desktop has the screen to itself: beside the chat, the
          chat's own profile header already names the bot, and a second,
          larger copy of a long bot name just pushes the desktop down. */}
      {bot && view === 'desktop' && (singlePanel || !isBigScreen) && (
        <Box
          sx={{
            minHeight: 64,
            px: 2,
            display: 'flex',
            alignItems: 'center',
            gap: 1.25,
            flexShrink: 0,
            borderBottom: `1px solid ${dividerColor}`,
            backgroundColor: 'background.paper',
          }}
        >
          <BotPortrait portraitIndex={bot.portrait_index} size={36} />
          <Typography variant="h6" component="h2" sx={{ fontWeight: 600 }}>
            {botName}&apos;s desktop
          </Typography>
        </Box>
      )}
      {bot && view === 'chat' && (
        <Box sx={{ flexShrink: 0, borderBottom: `1px solid ${dividerColor}` }}>
          <BotProfile bot={bot} expanded={expandedBotProfile} />
        </Box>
      )}
      {/* A collapsed workspace hands its header to the chat pane. */}
      {!(isBigScreen && contentCollapsed && !singlePanel) && (
        <Box sx={{ flexShrink: 0, borderBottom: `1px solid ${dividerColor}` }}>
          {toolbar()}
        </Box>
      )}
      <Box
        sx={{
          flex: 1,
          minHeight: 0,
          minWidth: 0,
          display: 'flex',
          flexDirection: 'column',
          overflow: view === 'details' || view === 'usage' ? 'auto' : 'hidden',
          p: view === 'details' || view === 'usage' ? 2 : 0,
        }}
      >
        {shownSurface}
      </Box>
    </Box>
  )

  const chat = (
    <Box sx={{ height: '100%', minHeight: 0, minWidth: 0, display: 'flex', flexDirection: 'column', overflow: 'hidden' }}>
      {(bot || contentCollapsed) && (
        <Box
          sx={{
            minHeight: bot ? undefined : 53,
            px: bot ? 0 : 1,
            pt: bot ? 0 : 1,
            pb: bot ? 0 : 0.5,
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            gap: 1,
            position: 'relative',
            flexShrink: 0,
            borderBottom: `1px solid ${dividerColor}`,
            backgroundColor: 'background.paper',
            boxSizing: 'border-box',
          }}
        >
          {bot ? <BotProfile bot={bot} expanded={expandedBotProfile} /> : <Box />}
          {/* Chat only: the workspace header is hidden, so its status and
              layout control come here, as on a task. */}
          {contentCollapsed && (
            <Box sx={{ position: bot ? 'absolute' : 'static', top: 8, right: 8, display: 'flex', alignItems: 'center', gap: 1, flexShrink: 0 }}>
              {hasLifecycle && !bot && <SandboxStatusIndicator state={indicatorState} />}
              <WorkspaceLayoutMenu value={workspaceLayout} onChange={handleWorkspaceLayoutChange} />
            </Box>
          )}
        </Box>
      )}
      {prProposalCards}
      <Box sx={{ flex: 1, minHeight: 0, minWidth: 0, overflow: 'hidden' }}>
        {children}
      </Box>
    </Box>
  )

  // The terminal drawer sits under the whole workspace — chat and content
  // alike — exactly as on the spec task page, not inside the right panel.
  const terminalDrawer = terminalOpen && sessionId ? (
    <Suspense
      fallback={(
        <Box role="status" sx={{ height: 64, display: 'grid', placeItems: 'center' }}>
          <Typography color="text.secondary">Loading terminal...</Typography>
        </Box>
      )}
    >
      <SpecTaskTerminalDrawer
        sessionId={sessionId}
        running={desktopRunning}
        height={terminalHeight}
        onHeightChange={handleTerminalHeight}
        onClose={() => updateTerminalOpen(false)}
        onCopyToChat={(text) => onAppendToChat?.(text)}
      />
    </Suspense>
  ) : null

  const activationError = bot?.activation_error
    && (!sessionId
      || !/insufficient balance/i.test(bot.activation_error)
      || (isBigScreen ? chatCollapsed : view !== 'chat')) ? (
    <Alert
      severity="error"
      role="alert"
      sx={{ flexShrink: 0 }}
      action={bot.status === 'stopped' && onStart ? (
        <Button color="inherit" size="small" onClick={onStart} disabled={lifecycleBusy || starting}>
          Start bot
        </Button>
      ) : undefined}
    >
      {bot.activation_error}
    </Alert>
  ) : null

  if (!isBigScreen) {
    return (
      <Box sx={{ height: '100%', minHeight: 0, display: 'flex', flexDirection: 'column', overflow: 'hidden' }}>
        {activationError}
        <Box sx={{ flex: 1, minHeight: 0, display: 'flex', flexDirection: 'column', overflow: 'hidden' }}>
          {content()}
        </Box>
        {terminalDrawer}
      </Box>
    )
  }

  if (chatCollapsed) {
    return (
      <Box sx={{ height: '100%', minHeight: 0, display: 'flex', flexDirection: 'column', overflow: 'hidden' }}>
        {activationError}
        <Box sx={{ flex: 1, minHeight: 0, display: 'flex', flexDirection: 'column', overflow: 'hidden' }}>
          {content(true)}
        </Box>
        {terminalDrawer}
      </Box>
    )
  }

  return (
    <Box sx={{ height: '100%', minHeight: 0, display: 'flex', flexDirection: 'column', overflow: 'hidden' }}>
    {activationError}
    <PanelGroup
      id="org-agent-session-workspace"
      orientation="horizontal"
      defaultLayout={contentCollapsed || collapseContentAfterSplitRef.current
        ? { 'org-agent-session-chat': 100, 'org-agent-session-desktop': 0 }
        : savedLayout ?? {
            'org-agent-session-chat': 50,
            'org-agent-session-desktop': 50,
          }}
      onLayoutChange={(layout) => {
        if (layout['org-agent-session-desktop'] === 0) {
          collapseContentAfterSplitRef.current = false
        }
        if (layout['org-agent-session-chat'] > 0 && layout['org-agent-session-desktop'] > 0) {
          lastExpandedContentSizeRef.current = layout['org-agent-session-desktop']
          savePanelLayout(layoutKey, layout, panelIds)
        }
      }}
      style={{ flex: 1, minHeight: 0, width: '100%' }}
    >
      <Panel
        id="org-agent-session-chat"
        defaultSize="50%"
        minSize="25%"
        style={{ overflow: 'hidden', minWidth: 0, minHeight: 0 }}
      >
        {chat}
      </Panel>
      <PanelResizeHandle
        id="org-agent-session-resize"
        style={{
          width: contentCollapsed ? 0 : 6,
          flexGrow: 0,
          flexShrink: 0,
          flexBasis: contentCollapsed ? 0 : 6,
          background: dividerColor,
          cursor: contentCollapsed ? 'default' : 'col-resize',
          outline: 'none',
          overflow: 'hidden',
        }}
      />
      <Panel
        id="org-agent-session-desktop"
        defaultSize="50%"
        minSize="30%"
        collapsible
        collapsedSize={0}
        panelRef={contentPanelRef}
        onResize={(size) => updateContentCollapsed(size.asPercentage === 0)}
        style={{ overflow: 'hidden', minWidth: 0, minHeight: 0 }}
      >
        {content()}
      </Panel>
    </PanelGroup>
    {terminalDrawer}
    </Box>
  )
}

// The PR proposal cards sit beside the chat (children), not inside it, so the
// collapse scope wraps both: sending a message collapses them.
const OrgAgentSessionWorkspace: FC<OrgAgentSessionWorkspaceProps> = (props) => (
  <ActionCardCollapseScope>
    <OrgAgentSessionWorkspaceContent {...props} />
  </ActionCardCollapseScope>
)

export default OrgAgentSessionWorkspace
