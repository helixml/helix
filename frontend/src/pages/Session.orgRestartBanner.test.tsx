// Covers the restart-required banner mount on the full-page org session
// chat surface (`<Session orgChatView />`). This is a
// heavy page component with many data hooks; every one is mocked below so
// the test exercises only the wiring this change touches: deriving the bot
// id from `session.data.config.org_worker_id`, looking the bot up via
// `useHelixOrgBot`, and driving `AgentRestartRequiredBanner.visible` off
// `bot.restart_required`.

import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import Session from './Session'

class StubIntersectionObserver implements IntersectionObserver {
  root: Element | Document | null = null
  rootMargin = ''
  thresholds: ReadonlyArray<number> = []
  observe() {}
  unobserve() {}
  disconnect() {}
  takeRecords(): IntersectionObserverEntry[] { return [] }
}
// jsdom does not implement IntersectionObserver; Session.tsx's virtualized
// scroll-loading effect constructs one on mount regardless of interaction
// count, so it needs a stub even though this test never triggers it.
;(global as any).IntersectionObserver = StubIntersectionObserver
// jsdom does not implement Element.scrollTo either; Session.tsx calls it
// from a couple of setTimeout-deferred scroll effects that fire regardless
// of what this test asserts on.
Element.prototype.scrollTo = vi.fn()

const mocks = vi.hoisted(() => ({
  router: {
    params: { org_id: 'acme', session_id: 'ses-1' } as Record<string, string>,
    name: 'org_bot_session',
    navigate: vi.fn(),
    navigateReplace: vi.fn(),
    setParams: vi.fn(),
  },
  getSession: vi.fn(),
  restartRequired: false,
  restartMutateAsync: vi.fn(),
  restartIsPending: false,
  activateMutateAsync: vi.fn(),
  snackbarError: vi.fn(),
  pageProps: undefined as Record<string, unknown> | undefined,
  botCodeAgentConfig: undefined as Record<string, unknown> | undefined,
  executionControlsProps: undefined as Record<string, unknown> | undefined,
  latestInteractions: undefined as { id: string; state: string }[] | undefined,
}))

const sessionData = {
  id: 'ses-1',
  name: 'Org bot session',
  owner: 'user-1',
  organization_id: 'acme',
  project_id: '',
  type: 'text',
  mode: 'inference',
  interactions: [] as unknown[],
  config: { org_worker_id: 'bot-one' } as { org_worker_id: string; agent_type?: string },
}

vi.mock('../hooks/useRouter', () => ({ default: () => mocks.router }))
vi.mock('../hooks/useApi', () => ({ default: () => ({ getApiClient: () => ({}) }) }))
vi.mock('../hooks/useSnackbar', () => ({
  default: () => ({ success: vi.fn(), error: mocks.snackbarError, info: vi.fn() }),
}))
vi.mock('../hooks/useAccount', () => ({
  default: () => ({
    user: { id: 'user-1' },
    admin: false,
    serverConfig: {},
    setMobileMenuOpen: vi.fn(),
    onLogin: vi.fn(),
  }),
}))
vi.mock('../hooks/useLightTheme', () => ({
  default: () => ({ isLight: true, border: '1px solid #eee', scrollbar: {} }),
}))
vi.mock('../hooks/useSubscriptionGate', () => ({
  default: () => ({ paywallActive: false, navigateToBilling: vi.fn() }),
}))
vi.mock('../hooks/useCodeAgentConfigChange', () => ({ default: () => vi.fn() }))
vi.mock('@mui/material/useMediaQuery', () => ({ default: () => true }))
vi.mock('../contexts/streaming', () => ({
  useStreaming: () => ({
    NewInference: vi.fn(),
    setCurrentSessionId: vi.fn(),
    currentResponses: new Map(),
  }),
}))
vi.mock('../services/sessionService', () => ({
  useGetSession: (sessionId: string) => {
    mocks.getSession(sessionId)
    return { data: { data: sessionData }, refetch: vi.fn() }
  },
  useUpdateSession: () => ({ mutate: vi.fn() }),
  useGetSessionIdleStatus: () => ({ data: undefined }),
  useGetSessionExecutionConfig: () => ({ data: undefined }),
  useUpdateSessionExecutionConfig: () => ({ mutateAsync: vi.fn(), isPending: false }),
  useListSessionSteps: () => ({ data: [] }),
  useListInteractions: () => ({
    data: mocks.latestInteractions ? { data: { interactions: mocks.latestInteractions } } : undefined,
  }),
}))
vi.mock('../services/userService', () => ({
  useGetConfig: () => ({ data: { edition: 'self-hosted' } }),
}))
vi.mock('../services/projectService', () => ({
  useGetProject: (projectId: string) => ({
    data: projectId ? { id: projectId, name: 'Test project' } : undefined,
  }),
}))
vi.mock('../services/helixOrgService', () => ({
  useHelixOrgBot: (botId?: string) => ({
    data: botId ? { bot: {
      id: botId,
      restart_required: mocks.restartRequired,
      code_agent_config: mocks.botCodeAgentConfig,
    } } : undefined,
  }),
  useRestartBotAgent: () => ({
    mutateAsync: mocks.restartMutateAsync,
    isPending: mocks.restartIsPending,
  }),
  useActivateBot: () => ({ mutateAsync: mocks.activateMutateAsync, isPending: false }),
  useStopBotAgent: () => ({ mutateAsync: vi.fn(), isPending: false }),
}))
vi.mock('../components/system/Page', () => ({
  default: ({ children, ...props }: { children: React.ReactNode }) => {
    mocks.pageProps = props
    return <div>{children}</div>
  },
}))
vi.mock('../components/helix-org/OrgAgentSessionWorkspace', () => ({
  default: ({ children, onStart }: { children: React.ReactNode; onStart?: () => void }) => (
    <div>
      {onStart && <button onClick={onStart}>Start agent</button>}
      {children}
    </div>
  ),
}))
vi.mock('../components/session/InteractionLiveStream', () => ({ default: () => null }))
vi.mock('../components/session/Interaction', () => ({ default: () => null }))
vi.mock('../components/session/AgentChat', () => ({
  default: ({ leadingActions }: { leadingActions?: React.ReactNode }) => (
    <div>Agent chat {leadingActions}</div>
  ),
}))
vi.mock('../components/agent/CodeAgentExecutionControls', () => ({
  default: (props: Record<string, unknown>) => {
    mocks.executionControlsProps = props
    return <div>Execution controls</div>
  },
}))
vi.mock('../components/session/SessionToolbar', () => ({ default: () => null }))
vi.mock('../components/session/ChatTurnNavigator', () => ({ default: () => null }))
vi.mock('../components/common/RobustPromptInput', () => ({ default: () => <div>Prompt input</div> }))

describe('Session org chat restart banner', () => {
  beforeEach(() => {
    mocks.router.params = { org_id: 'acme', session_id: 'ses-1' }
    mocks.router.name = 'org_bot_session'
    mocks.router.navigateReplace.mockReset()
    mocks.getSession.mockReset()
    mocks.restartRequired = false
    mocks.restartMutateAsync.mockReset()
    mocks.restartIsPending = false
    mocks.activateMutateAsync.mockReset()
    mocks.activateMutateAsync.mockResolvedValue({})
    mocks.snackbarError.mockReset()
    mocks.pageProps = undefined
    mocks.botCodeAgentConfig = undefined
    mocks.executionControlsProps = undefined
    mocks.latestInteractions = undefined
    sessionData.project_id = ''
    sessionData.config.org_worker_id = 'bot-one'
    delete sessionData.config.agent_type
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('shows the restart banner when the session bot reports stale config', async () => {
    mocks.restartRequired = true
    render(<Session orgChatView />)
    expect(await screen.findByTestId('agent-restart-required-banner')).toBeInTheDocument()
  })

  it('does not show the restart banner when the bot config is current', async () => {
    mocks.restartRequired = false
    render(<Session orgChatView />)
    await screen.findByText('Prompt input')
    expect(screen.queryByTestId('agent-restart-required-banner')).toBeNull()
  })

  it('gates restart while the latest org agent turn is still running', async () => {
    sessionData.config.agent_type = 'zed_external'
    mocks.restartRequired = true
    mocks.latestInteractions = [{ id: 'turn-2', state: 'waiting' }]
    const view = render(<Session orgChatView />)

    await waitFor(() => expect(screen.getByRole('button', { name: 'Restart' })).toBeDisabled())
    expect(screen.getByLabelText('The org bot is working — restart when the current turn finishes')).toBeInTheDocument()

    mocks.latestInteractions = [{ id: 'turn-2', state: 'complete' }]
    view.rerender(<Session orgChatView />)
    await waitFor(() => expect(screen.getByRole('button', { name: 'Restart' })).toBeEnabled())
  })

  it('passes the bot execution config to the chat runtime control', async () => {
    sessionData.config.agent_type = 'zed_external'
    mocks.botCodeAgentConfig = {
      runtime: 'opencode',
      credential_type: 'api_key',
      provider_ref: 'provider-1',
      model: 'glm-5.3-flash',
      reasoning_effort: 'high',
    }

    render(<Session orgChatView />)
    await screen.findByText('Execution controls')

    expect(mocks.executionControlsProps?.botDefaultConfig).toEqual(mocks.botCodeAgentConfig)
  })

  it('shows the API error when starting the bot is rejected', async () => {
    sessionData.config.agent_type = 'zed_external'
    mocks.activateMutateAsync.mockRejectedValue({
      response: { data: { error: 'This organization is already running 32 agents. Stop one and try again.' } },
    })
    render(<Session orgChatView />)

    fireEvent.click(await screen.findByRole('button', { name: 'Start agent' }))

    await waitFor(() => {
      expect(mocks.snackbarError).toHaveBeenCalledWith(
        'This organization is already running 32 agents. Stop one and try again.',
      )
    })
  })

  it('does not scroll to the latest message after the user scrolls up', () => {
    vi.useFakeTimers()
    sessionData.interactions = [{ id: 'turn-1', state: 'waiting' }]
    const view = render(<Session orgChatView />)
    const container = document.querySelector<HTMLElement>('[data-session-scroll-container]')!
    Object.defineProperties(container, {
      scrollTop: { configurable: true, writable: true, value: 400 },
      scrollHeight: { configurable: true, writable: true, value: 1000 },
      clientHeight: { configurable: true, writable: true, value: 200 },
    })
    act(() => vi.runOnlyPendingTimers())
    vi.mocked(Element.prototype.scrollTo).mockClear()

    container.scrollTop = 200
    fireEvent.scroll(container)
    sessionData.interactions = [{ id: 'turn-1', state: 'complete' }]
    view.rerender(<Session orgChatView />)
    act(() => vi.runOnlyPendingTimers())

    expect(Element.prototype.scrollTo).not.toHaveBeenCalled()
  })

  it('does not scroll to the latest message after a small scroll up near the bottom', () => {
    vi.useFakeTimers()
    sessionData.interactions = [{ id: 'turn-1', state: 'waiting' }]
    const view = render(<Session orgChatView />)
    const container = document.querySelector<HTMLElement>('[data-session-scroll-container]')!
    Object.defineProperties(container, {
      scrollTop: { configurable: true, writable: true, value: 800 },
      scrollHeight: { configurable: true, writable: true, value: 1000 },
      clientHeight: { configurable: true, writable: true, value: 200 },
    })
    act(() => vi.runOnlyPendingTimers())
    fireEvent.scroll(container)
    vi.mocked(Element.prototype.scrollTo).mockClear()

    container.scrollTop = 790
    fireEvent.scroll(container)
    sessionData.interactions = [{ id: 'turn-1', state: 'complete' }]
    view.rerender(<Session orgChatView />)
    act(() => vi.runOnlyPendingTimers())

    expect(Element.prototype.scrollTo).not.toHaveBeenCalled()
  })

  it('resumes following after the user scrolls back down to the bottom', () => {
    vi.useFakeTimers()
    sessionData.interactions = [{ id: 'turn-1', state: 'waiting' }]
    const view = render(<Session orgChatView />)
    const container = document.querySelector<HTMLElement>('[data-session-scroll-container]')!
    Object.defineProperties(container, {
      scrollTop: { configurable: true, writable: true, value: 800 },
      scrollHeight: { configurable: true, writable: true, value: 1000 },
      clientHeight: { configurable: true, writable: true, value: 200 },
    })
    act(() => vi.runOnlyPendingTimers())
    fireEvent.scroll(container)

    container.scrollTop = 700
    fireEvent.scroll(container)
    container.scrollTop = 800
    fireEvent.scroll(container)
    vi.mocked(Element.prototype.scrollTo).mockClear()

    sessionData.interactions = [{ id: 'turn-1', state: 'complete' }]
    view.rerender(<Session orgChatView />)
    act(() => vi.runOnlyPendingTimers())

    expect(Element.prototype.scrollTo).toHaveBeenCalled()
  })

  it('loads an explicitly resolved session without requiring it in the URL', async () => {
    mocks.router.params = { org_id: 'acme', bot_id: 'bot-one' }
    render(<Session orgChatView sessionId="ses-current" />)

    expect(mocks.getSession).toHaveBeenCalledWith('ses-current')
  })

  it('replaces a legacy org-bot session URL with the stable bot URL', async () => {
    mocks.router.name = 'org_session'
    render(<Session orgChatView />)

    expect(mocks.router.navigateReplace).toHaveBeenCalledWith('org_bot_session', {
      org_id: 'acme',
      bot_id: 'bot-one',
    })
  })

  it('uses the non-clickable org context crumb for an org bot session', async () => {
    render(<Session orgChatView />)
    await screen.findByText('Prompt input')

    expect(mocks.pageProps?.breadcrumbs).toEqual([])
    expect(mocks.pageProps?.orgBreadcrumbs).toBe(true)
  })

  it('keeps project breadcrumbs for an org chat without a bot', async () => {
    sessionData.project_id = 'project-one'
    sessionData.config.org_worker_id = ''
    render(<Session orgChatView />)
    await screen.findByText('Prompt input')

    expect(mocks.pageProps?.breadcrumbs).toEqual([
      { title: 'Projects', routeName: 'projects' },
      {
        title: 'Test project',
        routeName: 'project-specs',
        params: { id: 'project-one' },
      },
    ])
  })
})
