// The org bot chat route must never download the full transcript: a long
// Chief of Staff conversation is several MB per read. Everything except the
// API client and the leaf UI is real here (sessionService, React Query,
// useSandboxState), so this asserts the actual requests made on mount,
// polling, window focus and invalidation.

import { act, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider, focusManager } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import Session from './Session'
import { GET_SESSION_QUERY_KEY } from '../services/sessionService'
import { useSandboxState } from '../components/external-agent/useSandboxState'
import { LongTranscriptServer } from '../test/fixtures/longTranscript'

const { router, apiClient } = vi.hoisted(() => ({
  router: {
    params: { org_id: 'acme', bot_id: 'chief-of-staff' } as Record<string, string>,
    name: 'org_bot_session',
    navigate: () => {},
    navigateReplace: () => {},
    setParams: () => {},
  },
  apiClient: {} as Record<string, any>,
}))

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

const sessionData = {
  id: 'ses-1',
  name: 'Org bot session',
  owner: 'user-1',
  organization_id: 'acme',
  project_id: '',
  type: 'text',
  mode: 'inference',
  config: { org_worker_id: 'chief-of-staff' } as { org_worker_id: string; agent_type?: string },
}

vi.mock('../hooks/useRouter', () => ({ default: () => router }))
vi.mock('../hooks/useApi', () => ({ default: () => ({ getApiClient: () => apiClient }) }))
vi.mock('../hooks/useSnackbar', () => ({
  default: () => ({ success: vi.fn(), error: vi.fn(), info: vi.fn() }),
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
vi.mock('../services/userService', () => ({
  useGetConfig: () => ({ data: { edition: 'self-hosted' } }),
}))
vi.mock('../services/projectService', () => ({
  useGetProject: (projectId: string) => ({
    data: projectId ? { id: projectId, name: 'Test project' } : undefined,
  }),
}))
vi.mock('../services/helixOrgService', () => ({
  useHelixOrgBot: (botId?: string) => ({ data: botId ? { bot: { id: botId } } : undefined }),
  useRestartBotAgent: () => ({ mutateAsync: vi.fn(), isPending: false }),
  useActivateBot: () => ({ mutateAsync: vi.fn(), isPending: false }),
  useStopBotAgent: () => ({ mutateAsync: vi.fn(), isPending: false }),
}))
vi.mock('../components/system/Page', () => ({
  default: ({ children }: { children: React.ReactNode }) => <div>{children}</div>,
}))
// Stands in for the workspace's desktop tab, which polls sandbox state.
vi.mock('../components/helix-org/OrgAgentSessionWorkspace', () => ({
  default: ({ children, sessionId }: { children: React.ReactNode; sessionId: string }) => {
    useSandboxState(sessionId)
    return <div>{children}</div>
  },
}))
vi.mock('../components/session/InteractionLiveStream', () => ({ default: () => null }))
vi.mock('../components/session/Interaction', () => ({ default: () => null }))
vi.mock('../components/session/AgentChat', () => ({
  default: ({ leadingActions }: { leadingActions?: React.ReactNode }) => (
    <div>Agent chat {leadingActions}</div>
  ),
}))
vi.mock('../components/agent/CodeAgentExecutionControls', () => ({ default: () => null }))
vi.mock('../components/session/SessionToolbar', () => ({ default: () => null }))
vi.mock('../components/session/ChatTurnNavigator', () => ({ default: () => null }))
vi.mock('../components/common/RobustPromptInput', () => ({ default: () => <div>Prompt input</div> }))


const transcript = new LongTranscriptServer(400)

const ok = <T,>(data: T) => Promise.resolve({ data })

const sessionDetailCalls = () => apiClient.v1SessionsDetail.mock.calls as [string, Record<string, string> | undefined][]
const fullSessionReads = () => sessionDetailCalls().filter(([, query]) => query?.skipInteractions !== '1')

const renderSession = () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const view = render(
    <QueryClientProvider client={queryClient}>
      <Session orgChatView sessionId="ses-1" />
    </QueryClientProvider>,
  )
  return { queryClient, view }
}

describe('Session org bot chat transcript loading', () => {
  beforeEach(() => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    sessionData.config = { org_worker_id: 'chief-of-staff', agent_type: 'zed_external' }
    for (const key of Object.keys(apiClient)) delete apiClient[key]
    apiClient.v1SessionsDetail = vi.fn((_id: string, query?: Record<string, string>) => ok({
      ...sessionData,
      interactions: query?.skipInteractions === '1' ? undefined : transcript.interactions,
    }))
    apiClient.v1SessionsInteractionsDetail = vi.fn((_id: string, query: { page: number; per_page: number }) =>
      ok(transcript.page(query.page, query.per_page)))
    apiClient.v1SessionsStepInfoDetail = vi.fn(() => ok([]))
    apiClient.v1SessionsExecutionConfigDetail = vi.fn(() => ok({}))
    apiClient.v1SessionsSandboxStateDetail = vi.fn(() => ok({}))
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('makes no full-transcript request on mount, polling, focus or invalidation', async () => {
    const { queryClient } = renderSession()
    await screen.findByText('Prompt input')

    await act(async () => { await vi.advanceTimersByTimeAsync(60_000) })
    await act(async () => {
      focusManager.setFocused(false)
      focusManager.setFocused(true)
      await queryClient.invalidateQueries({ queryKey: GET_SESSION_QUERY_KEY('ses-1') })
      await vi.advanceTimersByTimeAsync(5_000)
    })

    expect(sessionDetailCalls().length).toBeGreaterThan(1)
    expect(fullSessionReads()).toEqual([])
    // The latest turn is read through the paginated API, one row at a time.
    expect(apiClient.v1SessionsInteractionsDetail).toHaveBeenCalledWith(
      'ses-1', expect.objectContaining({ page: 0, per_page: 1, order: 'desc' }),
    )
  })

  it('still reads the full transcript for a plain model chat rendered by the legacy view', async () => {
    sessionData.config = { org_worker_id: '' } as typeof sessionData.config
    renderSession()
    await vi.waitFor(() => expect(fullSessionReads().length).toBeGreaterThan(0))
  })
})
