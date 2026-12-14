import { fireEvent, render, screen } from '@testing-library/react'
import type { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import OrgAgentSessionWorkspace from './OrgAgentSessionWorkspace'
import { botSandboxIndicatorState } from './BotProfile'

const mocks = vi.hoisted(() => ({
  isBigScreen: true,
  resizedTo: vi.fn(),
  setKeepAlive: vi.fn(),
  prProposals: [] as Array<{ id: string; title: string; status: string }>,
}))

vi.mock('../../hooks/useIsBigScreen', () => ({ default: () => mocks.isBigScreen }))
vi.mock('../../hooks/useLightTheme', () => ({ default: () => ({ isLight: true }) }))
vi.mock('../../hooks/useIsPhone', () => ({ default: () => false }))
// Unmeasured (0): every primary view stays inline.
vi.mock('../../hooks/useElementWidth', () => ({ useElementWidth: () => [() => undefined, 0] }))
vi.mock('../external-agent/ExternalAgentDesktopViewer', () => ({
  default: ({ sessionId }: { sessionId: string }) => <div>Desktop for {sessionId}</div>,
}))
vi.mock('../tasks/DiffViewer', () => ({
  default: ({ sessionId, primarySurface }: { sessionId: string; primarySurface: string }) => (
    <div>{primarySurface} for {sessionId}</div>
  ),
}))
vi.mock('../tasks/SandboxBrowser', () => ({
  default: ({ sessionId }: { sessionId: string }) => <div>Browser for {sessionId}</div>,
}))
vi.mock('../tasks/SpecTaskTerminalDrawer', () => ({
  default: ({ sessionId }: { sessionId: string }) => <div>Terminal for {sessionId}</div>,
}))
vi.mock('../../services/helixOrgService', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../services/helixOrgService')>()),
  useSetBotKeepAlive: () => ({ mutate: mocks.setKeepAlive, isPending: false }),
}))
vi.mock('../../services/specTaskPRProposalService', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../services/specTaskPRProposalService')>()),
  usePRProposals: () => ({ data: mocks.prProposals }),
}))
vi.mock('../tasks/PRProposalCard', () => ({
  default: ({ proposal }: { proposal: { id: string; title: string } }) => <div data-testid={`pr-proposal-${proposal.id}`}>{proposal.title}</div>,
}))
vi.mock('./OrgAgentSettingsPane', () => ({
  default: ({ sessionId, bot, instance }: { sessionId: string; bot: { id: string }; instance?: { runtime?: string } }) => (
    <div>Settings for {sessionId} of {bot.id}{instance ? ` as instance (${instance.runtime})` : ''}</div>
  ),
}))
vi.mock('../session/SubagentsPanel', () => ({
  default: ({ interactions }: { interactions: readonly unknown[] }) => <div>Subagents from {interactions.length} interactions</div>,
}))
vi.mock('react-resizable-panels', () => ({
  Group: ({ children, defaultLayout, onLayoutChange }: {
    children: ReactNode
    defaultLayout: Record<string, number>
    onLayoutChange: (layout: Record<string, number>) => void
  }) => <div data-testid="workspace-layout" data-layout={JSON.stringify(defaultLayout)}>
    <button onClick={() => onLayoutChange({
      'org-agent-session-chat': 45,
      'org-agent-session-desktop': 55,
    })}>Simulate split resize</button>
    {children}
  </div>,
  Panel: ({ children, panelRef, onResize }: {
    children: ReactNode
    panelRef?: { current: unknown }
    onResize?: (size: { asPercentage: number }) => void
  }) => {
    if (panelRef) {
      panelRef.current = {
        getSize: () => ({ asPercentage: 55 }),
        collapse: () => onResize?.({ asPercentage: 0 }),
        expand: () => onResize?.({ asPercentage: 55 }),
        resize: (size: string) => mocks.resizedTo(size),
      }
    }
    return <div>{children}</div>
  },
  Separator: () => <div />,
}))

const runningBot = {
  id: 'b-eng',
  status: 'running',
  sandbox_status: 'running',
  portrait_index: 5,
  effective_sandbox_runtime: 'ubuntu-desktop',
} as const

const chooseLayout = (label: string) => {
  fireEvent.click(screen.getByRole('button', { name: /^Layout: / }))
  fireEvent.click(screen.getByRole('menuitemradio', { name: label }))
}

const openMoreView = (label: string) => {
  fireEvent.click(screen.getByRole('button', { name: /^More views/ }))
  fireEvent.click(screen.getByRole('menuitem', { name: label }))
}

describe('OrgAgentSessionWorkspace', () => {
  beforeEach(() => {
    mocks.isBigScreen = true
    mocks.resizedTo.mockReset()
    mocks.setKeepAlive.mockReset()
    mocks.prProposals = []
    localStorage.clear()
  })

  it('shows chat and desktop together on larger screens', () => {
    render(
      <OrgAgentSessionWorkspace sessionId="session-one" organizationId="acme">
        <div>Session chat</div>
      </OrgAgentSessionWorkspace>,
    )

    expect(screen.getByText('Session chat')).toBeInTheDocument()
    expect(screen.getByText('Desktop for session-one')).toBeInTheDocument()
    expect(screen.queryByText(/Your Helix bot/i)).not.toBeInTheDocument()
  })

  it('identifies the bot conversation and its desktop', () => {
    render(
      <OrgAgentSessionWorkspace
        sessionId="session-chief"
        organizationId="acme"
        bot={{ ...runningBot, id: 'chief-of-staff', name: 'Chief of Staff' } as any}
      >
        <div>Session chat</div>
      </OrgAgentSessionWorkspace>,
    )

    expect(screen.getByRole('heading', { name: 'Chief of Staff' })).toBeInTheDocument()
    expect(screen.getByText('Your Helix bot')).toBeInTheDocument()
    expect(screen.getByText('Ready to chat')).toBeInTheDocument()
    expect(screen.getByTestId('bot-profile-compact')).toBeInTheDocument()
    expect(screen.queryByTestId('bot-profile-expanded')).not.toBeInTheDocument()
    // Beside the chat, the bot is named once — not again over its desktop.
    expect(screen.queryByRole('heading', { name: "Chief of Staff's desktop" })).not.toBeInTheDocument()
  })

  it('names the desktop when it has the screen to itself', () => {
    localStorage.setItem('helix.orgAgentSession.chatCollapsed.acme', 'true')
    render(
      <OrgAgentSessionWorkspace
        sessionId="session-chief"
        organizationId="acme"
        bot={{ ...runningBot, id: 'chief-of-staff', name: 'Chief of Staff' } as any}
      >
        <div>Session chat</div>
      </OrgAgentSessionWorkspace>,
    )
    expect(screen.getByRole('heading', { name: "Chief of Staff's desktop" })).toBeInTheDocument()
  })

  it('replaces the compact banner with the expanded new-conversation profile', () => {
    render(
      <OrgAgentSessionWorkspace
        sessionId="session-chief"
        organizationId="acme"
        bot={{ ...runningBot, id: 'chief-of-staff', name: 'Chief of Staff' } as any}
        expandedBotProfile
      >
        <div>Session chat</div>
      </OrgAgentSessionWorkspace>,
    )

    expect(screen.getByTestId('bot-profile-expanded')).toBeInTheDocument()
    expect(screen.queryByTestId('bot-profile-compact')).not.toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: "Chief of Staff's desktop" })).not.toBeInTheDocument()
  })

  it('reports bot work and failure states without claiming it is available', () => {
    const view = render(
      <OrgAgentSessionWorkspace
        sessionId="session-chief"
        organizationId="acme"
        bot={{ ...runningBot, agent_work_state: 'working' } as any}
      >
        <div>Session chat</div>
      </OrgAgentSessionWorkspace>,
    )

    expect(screen.getByText('Replying')).toBeInTheDocument()
    expect(screen.queryByText('Ready to chat')).not.toBeInTheDocument()

    view.rerender(
      <OrgAgentSessionWorkspace
        sessionId="session-chief"
        organizationId="acme"
        bot={{ ...runningBot, status: 'stopped', sandbox_status: 'stopped', agent_work_state: 'working' } as any}
      >
        <div>Session chat</div>
      </OrgAgentSessionWorkspace>,
    )

    expect(screen.getByText('Stopped')).toBeInTheDocument()
    expect(screen.queryByText('Replying')).not.toBeInTheDocument()

    view.rerender(
      <OrgAgentSessionWorkspace
        sessionId="session-chief"
        organizationId="acme"
        bot={{ ...runningBot, activation_error: 'Agent stopped unexpectedly' } as any}
      >
        <div>Session chat</div>
      </OrgAgentSessionWorkspace>,
    )

    expect(screen.getByText('Needs attention')).toBeInTheDocument()
    expect(screen.queryByText('Ready to chat')).not.toBeInTheDocument()
  })

  it('shows the latest activation error above the workspace', () => {
    const onStart = vi.fn()
    render(
      <OrgAgentSessionWorkspace
        sessionId="session-error"
        organizationId="acme"
        bot={{
          ...runningBot,
          status: 'stopped',
          activation_error: 'This organization is already running 32 agents. Stop one and try again.',
        } as any}
        onStart={onStart}
      >
        <div>Session chat</div>
      </OrgAgentSessionWorkspace>,
    )

    expect(screen.getByRole('alert')).toHaveTextContent(
      'This organization is already running 32 agents. Stop one and try again.',
    )
    fireEvent.click(screen.getByRole('button', { name: 'Start bot' }))
    expect(onStart).toHaveBeenCalledOnce()
  })

  it('leaves insufficient-balance errors to the resolved session chat on desktop and mobile', () => {
    for (const isBigScreen of [true, false]) {
      mocks.isBigScreen = isBigScreen
      localStorage.setItem('helix.orgAgentSession.view.acme', 'chat')
      const view = render(
        <OrgAgentSessionWorkspace
          sessionId="session-error"
          organizationId="acme"
          bot={{
            ...runningBot,
            activation_error: 'agent startup failed: agent turn aborted: insufficient balance',
          } as any}
        >
          <div>Friendly session error</div>
        </OrgAgentSessionWorkspace>,
      )

      expect(screen.queryByRole('alert')).toBeNull()
      expect(screen.getByText('Friendly session error')).toBeInTheDocument()

      if (isBigScreen) chooseLayout('Workspace only')
      else fireEvent.click(screen.getByRole('button', { name: 'Desktop view' }))
      expect(screen.getByRole('alert')).toHaveTextContent('insufficient balance')
      view.unmount()
    }
  })

  it('keeps an insufficient-balance activation error before a session exists', () => {
    render(
      <OrgAgentSessionWorkspace
        sessionId=""
        organizationId="acme"
        bot={{
          ...runningBot,
          activation_error: 'agent startup failed: agent turn aborted: insufficient balance',
        } as any}
      >
        <div>Session chat</div>
      </OrgAgentSessionWorkspace>,
    )

    expect(screen.getByRole('alert')).toHaveTextContent('insufficient balance')
  })

  it('collapses and restores both sides of the desktop split', () => {
    render(
      <OrgAgentSessionWorkspace sessionId="session-panels" organizationId="acme">
        <div>Session chat</div>
      </OrgAgentSessionWorkspace>,
    )

    chooseLayout('Chat only')
    expect(screen.getByRole('button', { name: 'Layout: Chat only' })).toBeInTheDocument()
    // The terminal stays one click away in Chat only.
    expect(screen.getByRole('toolbar', { name: 'Task controls' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'More actions' }))
    expect(screen.getByRole('menuitem', { name: 'Terminal' })).toBeInTheDocument()
    fireEvent.keyDown(screen.getByRole('menu'), { key: 'Escape' })

    chooseLayout('Side-by-side')
    expect(screen.getByRole('button', { name: 'Layout: Side-by-side' })).toBeInTheDocument()

    chooseLayout('Workspace only')
    expect(screen.queryByText('Session chat')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Layout: Workspace only' })).toBeInTheDocument()

    chooseLayout('Side-by-side')
    expect(screen.getByText('Session chat')).toBeInTheDocument()
  })

  it('restores the closed task panel and its last expanded width after switching chats', () => {
    const first = render(
      <OrgAgentSessionWorkspace sessionId="session-one" organizationId="acme">
        <div>First chat</div>
      </OrgAgentSessionWorkspace>,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Simulate split resize' }))
    expect(JSON.parse(localStorage.getItem('helix.orgAgentSession.layout.acme') || '{}'))
      .toEqual({ 'org-agent-session-chat': 45, 'org-agent-session-desktop': 55 })
    chooseLayout('Chat only')
    expect(localStorage.getItem('helix.orgAgentSession.contentCollapsed.acme')).toBe('true')
    first.unmount()

    render(
      <OrgAgentSessionWorkspace sessionId="session-two" organizationId="acme">
        <div>Second chat</div>
      </OrgAgentSessionWorkspace>,
    )

    expect(screen.getByTestId('workspace-layout')).toHaveAttribute('data-layout', JSON.stringify({
      'org-agent-session-chat': 100,
      'org-agent-session-desktop': 0,
    }))
    expect(screen.getByRole('button', { name: 'Layout: Chat only' })).toBeInTheDocument()
    chooseLayout('Side-by-side')
    expect(mocks.resizedTo).toHaveBeenLastCalledWith('55%')
    expect(localStorage.getItem('helix.orgAgentSession.contentCollapsed.acme')).toBe('false')
  })

  it('restores chat and terminal visibility after switching chats', async () => {
    const first = render(
      <OrgAgentSessionWorkspace sessionId="session-one" organizationId="acme">
        <div>First chat</div>
      </OrgAgentSessionWorkspace>,
    )
    fireEvent.click(screen.getByRole('button', { name: /terminal/i }))
    chooseLayout('Workspace only')
    first.unmount()

    render(
      <OrgAgentSessionWorkspace sessionId="session-two" organizationId="acme">
        <div>Second chat</div>
      </OrgAgentSessionWorkspace>,
    )

    expect(screen.getByRole('button', { name: 'Layout: Workspace only' })).toBeInTheDocument()
    expect(await screen.findByText('Terminal for session-two')).toBeInTheDocument()
    chooseLayout('Side-by-side')
    expect(screen.getByText('Second chat')).toBeInTheDocument()
    expect(localStorage.getItem('helix.orgAgentSession.chatCollapsed.acme')).toBe('false')
  })

  it('lets smaller screens switch between chat and desktop', () => {
    mocks.isBigScreen = false
    render(
      <OrgAgentSessionWorkspace sessionId="session-two" organizationId="acme">
        <div>Session chat</div>
      </OrgAgentSessionWorkspace>,
    )

    // Chat is a tab on a phone-width layout; the default view is desktop.
    expect(screen.getByText('Desktop for session-two')).toBeInTheDocument()
    expect(screen.queryByText('Session chat')).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: /chat view/i }))

    expect(screen.getByText('Session chat')).toBeInTheDocument()
    expect(screen.queryByText('Desktop for session-two')).not.toBeInTheDocument()
  })

  it('keeps bot identity on smaller screens when switching from its desktop to chat', () => {
    mocks.isBigScreen = false
    render(
      <OrgAgentSessionWorkspace
        sessionId="session-mobile"
        organizationId="acme"
        bot={{ ...runningBot, id: 'chief-of-staff', name: 'Chief of Staff' } as any}
      >
        <div>Session chat</div>
      </OrgAgentSessionWorkspace>,
    )

    expect(screen.getByRole('heading', { name: "Chief of Staff's desktop" })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /chat view/i }))
    expect(screen.getByRole('heading', { name: 'Chief of Staff' })).toBeInTheDocument()
    expect(screen.getByText('Your Helix bot')).toBeInTheDocument()
  })

  it('switches between the diff, files, browser and details surfaces', () => {
    render(
      <OrgAgentSessionWorkspace sessionId="session-three" organizationId="acme" bot={runningBot as any}>
        <div>Session chat</div>
      </OrgAgentSessionWorkspace>,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Changes view' }))
    expect(screen.getByText('changes for session-three')).toBeInTheDocument()

    openMoreView('Files')
    expect(screen.getByText('files for session-three')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: /browser view/i }))
    expect(screen.getByText('Browser for session-three')).toBeInTheDocument()

    openMoreView('Settings')
    expect(screen.getByText('Settings for session-three of b-eng')).toBeInTheDocument()
  })

  it('shows subagents in the agents view instead of the desktop', () => {
    render(
      <OrgAgentSessionWorkspace
        sessionId="session-agents"
        organizationId="acme"
        bot={runningBot as any}
        subagentInteractions={[{ id: 'int-1' }, { id: 'int-2' }] as any}
      >
        <div>Session chat</div>
      </OrgAgentSessionWorkspace>,
    )

    openMoreView('Agents')
    expect(screen.getByText('Subagents from 2 interactions')).toBeInTheDocument()
    expect(screen.queryByText('Desktop for session-agents')).toBeNull()
  })

  // An instance has no bot of its own lifecycle, but its Settings view shows
  // the bot it belongs to, described as an instance.
  it('shows the parent bot settings for a bot instance', () => {
    render(
      <OrgAgentSessionWorkspace
        sessionId="session-instance"
        organizationId="acme"
        sessionSandbox={{ runtime: 'headless-ubuntu', state: 'running' }}
        instanceOf={runningBot as any}
      >
        <div>Session chat</div>
      </OrgAgentSessionWorkspace>,
    )

    openMoreView('Settings')
    expect(screen.getByText('Settings for session-instance of b-eng as instance (headless-ubuntu)')).toBeInTheDocument()
  })

  it('hides the desktop for a headless bot and opens on the diff view', () => {
    render(
      <OrgAgentSessionWorkspace
        sessionId="session-four"
        organizationId="acme"
        bot={{ ...runningBot, effective_sandbox_runtime: 'headless-ubuntu' } as any}
      >
        <div>Session chat</div>
      </OrgAgentSessionWorkspace>,
    )

    expect(screen.queryByRole('button', { name: /desktop view/i })).not.toBeInTheDocument()
    expect(screen.getByText('changes for session-four')).toBeInTheDocument()
    expect(screen.queryByText(/'s desktop/)).not.toBeInTheDocument()
  })

  it('toggles Keep Alive for the bot from the toolbar', () => {
    render(
      <OrgAgentSessionWorkspace sessionId="session-ka" organizationId="acme" bot={{ ...runningBot, keep_alive: false } as any}>
        <div>Session chat</div>
      </OrgAgentSessionWorkspace>,
    )
    fireEvent.click(screen.getByRole('button', { name: /keep alive off/i }))
    expect(mocks.setKeepAlive).toHaveBeenCalledWith({ botId: runningBot.id, keepAlive: true })
  })

  it('shows the bot pull request proposals awaiting a decision beside the chat', () => {
    mocks.prProposals = [
      { id: 'prp_pending', title: 'Playbook rules', status: 'pending' },
      { id: 'prp_opened', title: 'Already open', status: 'opened' },
    ]
    render(
      <OrgAgentSessionWorkspace sessionId="session-pr" organizationId="acme" bot={runningBot as any}>
        <div>Session chat</div>
      </OrgAgentSessionWorkspace>,
    )
    expect(screen.getByTestId('pr-proposal-prp_pending')).toBeTruthy()
    expect(screen.queryByTestId('pr-proposal-prp_opened')).toBeNull()
  })

  it('offers start for a stopped bot and stop for a running one', () => {
    const onStart = vi.fn()
    const onStop = vi.fn()
    const { rerender } = render(
      <OrgAgentSessionWorkspace
        sessionId="session-five"
        organizationId="acme"
        bot={{ ...runningBot, status: 'stopped', sandbox_status: 'stopped' } as any}
        onStart={onStart}
        onStop={onStop}
      >
        <div>Session chat</div>
      </OrgAgentSessionWorkspace>,
    )
    fireEvent.click(screen.getByRole('button', { name: /^start/i }))
    expect(onStart).toHaveBeenCalledTimes(1)

    rerender(
      <OrgAgentSessionWorkspace
        sessionId="session-five"
        organizationId="acme"
        bot={runningBot as any}
        onStart={onStart}
        onStop={onStop}
      >
        <div>Session chat</div>
      </OrgAgentSessionWorkspace>,
    )
    fireEvent.click(screen.getByRole('button', { name: /^stop/i }))
    expect(onStop).toHaveBeenCalledTimes(1)
  })

  it('opens the terminal drawer from the toolbar', () => {
    render(
      <OrgAgentSessionWorkspace sessionId="session-six" organizationId="acme" bot={runningBot as any}>
        <div>Session chat</div>
      </OrgAgentSessionWorkspace>,
    )
    fireEvent.click(screen.getByRole('button', { name: /terminal/i }))
    expect(screen.getByText('Terminal for session-six')).toBeInTheDocument()
  })
})

describe('botSandboxIndicatorState', () => {
  it('maps agent and sandbox status onto the indicator', () => {
    expect(botSandboxIndicatorState(undefined)).toBe('running')
    expect(botSandboxIndicatorState({ status: 'running' } as any)).toBe('running')
    expect(botSandboxIndicatorState({ status: 'stopped', sandbox_status: 'pending' } as any)).toBe('starting')
    expect(botSandboxIndicatorState({ status: 'stopped', sandbox_status: 'stopped' } as any)).toBe('stopped')
  })
})
