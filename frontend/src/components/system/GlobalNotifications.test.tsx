import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import GlobalNotifications from './GlobalNotifications'

// The panel now carries the Claude sign-in expiry banner, which reads a query,
// so rendering it needs the same provider the app supplies.
function renderNotifications() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={queryClient}>
      <GlobalNotifications />
    </QueryClientProvider>,
  )
}

const mocks = vi.hoisted(() => ({
  acknowledge: vi.fn(),
  fireNotification: vi.fn(),
  navigate: vi.fn(),
  browserNotificationsEnabled: false,
  extraEvents: [] as unknown[],
}))

const event = {
  id: 'event-1',
  user_id: 'user-1',
  organization_id: 'org-1',
  project_id: '',
  spec_task_id: '',
  event_type: 'org_message' as const,
  title: 'Message from Agent Two',
  description: 'Please review this.',
  created_at: new Date().toISOString(),
  acknowledged_at: undefined as string | undefined,
  metadata: { bot_id: 'bot-two' },
}

vi.mock('react-router5', () => ({
  useRouter: () => ({
    buildPath: (_name: string, params: Record<string, string>) => `/orgs/${params.org_id}/chart?bot_id=${params.bot_id}`,
    navigate: mocks.navigate,
  }),
}))
vi.mock('../../hooks/useAccount', () => ({
  default: () => ({
    orgNavigate: vi.fn(),
    organizationTools: { organizations: [{ id: 'org-1', name: 'acme', display_name: 'Acme' }] },
  }),
}))
vi.mock('../../hooks/useApi', () => ({ default: () => ({ getApiClient: vi.fn() }) }))
vi.mock('../../hooks/useLightTheme', () => ({
  default: () => ({
    isLight: true,
    textColor: '#111',
    textColorFaded: '#666',
    panelColor: '#fff',
    border: '1px solid #ddd',
  }),
}))
vi.mock('../../hooks/useNavigationHistory', () => ({ useNavigationHistory: () => [] }))
vi.mock('../../hooks/useAttentionEvents', () => ({
  useAttentionEvents: () => ({
    events: [event, ...mocks.extraEvents],
    newEvents: [event],
    acknowledge: mocks.acknowledge,
    dismiss: vi.fn(),
    snooze: vi.fn(),
    dismissAll: vi.fn(),
  }),
}))
vi.mock('../../hooks/useBrowserNotifications', () => ({
  useBrowserNotifications: () => ({
    shouldPrompt: false,
    isEnabled: mocks.browserNotificationsEnabled,
    disabledByUser: false,
    requestPermission: vi.fn(),
    setOptOut: vi.fn(),
    fireNotification: mocks.fireNotification,
  }),
}))

describe('org message notifications', () => {
  beforeEach(() => {
    mocks.acknowledge.mockReset()
    mocks.fireNotification.mockReset()
    mocks.navigate.mockReset()
    mocks.browserNotificationsEnabled = false
    mocks.extraEvents = []
    event.acknowledged_at = undefined
  })

  it('links to the agent chat and acknowledges before navigating', () => {
    renderNotifications()
    fireEvent.click(screen.getAllByRole('button')[0])

    expect(screen.queryByText('Respond')).not.toBeInTheDocument()
    const link = screen.getByRole('link', { name: 'Continue in agent chat' })
    expect(link).toHaveAttribute('href', '/orgs/acme/chart?bot_id=bot-two')
    fireEvent.click(link)

    expect(mocks.acknowledge).toHaveBeenCalledWith('event-1')
    expect(mocks.navigate).toHaveBeenCalledWith('helix_org_chart', {
      org_id: 'acme',
      bot_id: 'bot-two',
    })
  })

  it('hides the bell badge for read notifications while retaining the panel total', () => {
    event.acknowledged_at = new Date().toISOString()
    renderNotifications()

    const bellButton = screen.getAllByRole('button')[0]
    expect(within(bellButton).queryByText('1')).not.toBeInTheDocument()

    fireEvent.click(bellButton)
    expect(screen.getByText('1')).toBeInTheDocument()
  })

  it('opens the same agent chat from a browser notification', async () => {
    mocks.browserNotificationsEnabled = true
    renderNotifications()

    await waitFor(() => expect(mocks.fireNotification).toHaveBeenCalledOnce())
    mocks.fireNotification.mock.calls[0][3]()

    expect(mocks.acknowledge).toHaveBeenCalledWith('event-1')
    expect(mocks.navigate).toHaveBeenCalledWith('helix_org_chart', {
      org_id: 'acme',
      bot_id: 'bot-two',
    })
  })
})

describe('name filter', () => {
  const taskEvent = (id: string, taskName: string, projectName: string) => ({
    ...event,
    id,
    spec_task_id: `task-${id}`,
    project_id: 'prj-1',
    event_type: 'pr_ready' as const,
    title: 'PR ready',
    description: undefined,
    spec_task_name: taskName,
    project_name: projectName,
    metadata: {},
  })

  beforeEach(() => {
    mocks.browserNotificationsEnabled = false
    mocks.extraEvents = [
      taskEvent('t1', 'Add dark mode toggle', 'Frontend'),
      taskEvent('t2', 'Fix login redirect', 'Auth Service'),
    ]
  })

  function openPanel() {
    renderNotifications()
    fireEvent.click(screen.getAllByRole('button')[0])
    return screen.getByRole('textbox', { name: 'Filter alerts by name' })
  }

  it('filters case-insensitively on all words across task and project name', () => {
    const input = openPanel()
    fireEvent.change(input, { target: { value: 'DARK frontend' } })

    expect(screen.getByText('Add dark mode toggle')).toBeInTheDocument()
    expect(screen.queryByText('Fix login redirect')).not.toBeInTheDocument()
    expect(screen.queryByText('Message from Agent Two')).not.toBeInTheDocument()
    // Bell badge and header count both stay unfiltered.
    expect(screen.getAllByText('3')).toHaveLength(2)
  })

  it('matches org messages by their body', () => {
    const input = openPanel()
    fireEvent.change(input, { target: { value: 'please review' } })

    expect(screen.getByText('Message from Agent Two')).toBeInTheDocument()
    expect(screen.queryByText('Add dark mode toggle')).not.toBeInTheDocument()
  })

  it('shows an empty state and clears with the button and Escape', () => {
    const input = openPanel()
    fireEvent.change(input, { target: { value: 'nomatch' } })
    expect(screen.getByText('No alerts match "nomatch"')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Clear filter' }))
    expect(screen.getByText('Fix login redirect')).toBeInTheDocument()

    fireEvent.change(input, { target: { value: 'login' } })
    expect(screen.queryByText('Add dark mode toggle')).not.toBeInTheDocument()
    fireEvent.keyDown(input, { key: 'Escape' })
    expect(input).toHaveValue('')
    expect(screen.getByText('Add dark mode toggle')).toBeInTheDocument()
  })
})
