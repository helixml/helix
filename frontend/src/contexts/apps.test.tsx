import { useState } from 'react'
import type { ReactNode } from 'react'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

const mockV1AgentsList = vi.fn()
const mockV1AgentsDetail = vi.fn()
const mockAccount: {
  user: { id: string }
  organizationTools: { organization?: { id: string; name: string } }
} = {
  user: { id: 'usr_perf' },
  organizationTools: {
    organization: { id: 'org_perf', name: 'perf' },
  },
}
const mockRouter = {
  params: { org_id: 'perf' },
}

vi.mock('../hooks/useApi', () => ({
  default: () => ({
    getApiClient: () => ({
      v1AgentsList: mockV1AgentsList,
      v1AgentsDetail: mockV1AgentsDetail,
    }),
  }),
}))

vi.mock('../hooks/useAccount', () => ({
  default: () => mockAccount,
}))

vi.mock('../hooks/useRouter', () => ({
  default: () => mockRouter,
}))

vi.mock('../hooks/useSnackbar', () => ({
  default: () => ({ error: vi.fn() }),
}))

import { AppsContextProvider } from './apps'
import useApps from '../hooks/useApps'

const deferred = <T,>() => {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((next) => {
    resolve = next
  })
  return { promise, resolve }
}

const Consumer = ({ label }: { label: string }) => {
  const { apps } = useApps()
  return <div>{label}:{apps.map((app) => app.id).join(',')}</div>
}

const DetailConsumer = () => {
  const { app, loadApp } = useApps()
  return (
    <>
      <button onClick={() => void loadApp('app_detail')}>Load detail</button>
      <div>detail:{app?.id || ''}</div>
    </>
  )
}

const Wrapper = ({ children }: { children: ReactNode }) => {
  const [queryClient] = useState(() => new QueryClient({
    defaultOptions: { queries: { retry: false } },
  }))
  return (
    <QueryClientProvider client={queryClient}>
      <AppsContextProvider>{children}</AppsContextProvider>
    </QueryClientProvider>
  )
}

describe('AppsContextProvider request loading', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mockAccount.user.id = 'usr_perf'
    mockAccount.organizationTools.organization = { id: 'org_perf', name: 'perf' }
    mockRouter.params.org_id = 'perf'
  })

  it('does not fetch the app list without a consumer', () => {
    render(<div>Page without apps</div>, { wrapper: Wrapper })

    expect(mockV1AgentsList).not.toHaveBeenCalled()
  })

  it('loads once for concurrent consumers and shares the result', async () => {
    const response = deferred<{ data: Array<{ id: string }> }>()
    mockV1AgentsList.mockReturnValue(response.promise)

    render(
      <>
        <Consumer label="first" />
        <Consumer label="second" />
      </>,
      { wrapper: Wrapper },
    )

    expect(mockV1AgentsList).toHaveBeenCalledTimes(1)
    expect(mockV1AgentsList).toHaveBeenCalledWith({ organization_id: 'org_perf' })

    await act(async () => {
      response.resolve({ data: [{ id: 'app_perf' }] })
      await response.promise
    })

    expect(await screen.findByText('first:app_perf')).toBeInTheDocument()
    expect(screen.getByText('second:app_perf')).toBeInTheDocument()
  })

  it('waits for the routed organization before loading', async () => {
    mockAccount.organizationTools.organization = undefined
    mockV1AgentsList.mockResolvedValue({ data: [] })

    const rendered = render(<Consumer label="agent-list" />, { wrapper: Wrapper })

    expect(mockV1AgentsList).not.toHaveBeenCalled()

    mockAccount.organizationTools.organization = { id: 'org_perf', name: 'perf' }
    rendered.rerender(<Consumer label="agent-list" />)

    await waitFor(() => expect(mockV1AgentsList).toHaveBeenCalledTimes(1))
    expect(mockV1AgentsList).toHaveBeenCalledWith({ organization_id: 'org_perf' })
  })

  it('hides the previous organization list while the next scope loads', async () => {
    mockV1AgentsList.mockResolvedValueOnce({ data: [{ id: 'app_a' }] })
    const rendered = render(<Consumer label="agents" />, { wrapper: Wrapper })
    await screen.findByText('agents:app_a')

    const nextScope = deferred<{ data: Array<{ id: string }> }>()
    mockV1AgentsList.mockReturnValueOnce(nextScope.promise)
    mockRouter.params.org_id = 'bravo'
    mockAccount.organizationTools.organization = { id: 'org_b', name: 'bravo' }
    rendered.rerender(<Consumer label="agents" />)

    expect(screen.getByText('agents:')).toBeInTheDocument()
    expect(mockV1AgentsList).toHaveBeenLastCalledWith({ organization_id: 'org_b' })

    await act(async () => {
      nextScope.resolve({ data: [{ id: 'app_b' }] })
      await nextScope.promise
    })
    expect(await screen.findByText('agents:app_b')).toBeInTheDocument()

    mockV1AgentsList.mockResolvedValueOnce({ data: [{ id: 'app_a_fresh' }] })
    mockRouter.params.org_id = 'perf'
    mockAccount.organizationTools.organization = { id: 'org_perf', name: 'perf' }
    rendered.rerender(<Consumer label="agents" />)

    await waitFor(() => expect(mockV1AgentsList).toHaveBeenCalledTimes(3))
    expect(await screen.findByText('agents:app_a_fresh')).toBeInTheDocument()
  })

  it('does not reuse an app list after the authenticated identity changes', async () => {
    mockV1AgentsList.mockResolvedValueOnce({ data: [{ id: 'app_user_one' }] })
    const rendered = render(<Consumer label="agents" />, { wrapper: Wrapper })
    await screen.findByText('agents:app_user_one')

    const nextUser = deferred<{ data: Array<{ id: string }> }>()
    mockV1AgentsList.mockReturnValueOnce(nextUser.promise)
    mockAccount.user.id = 'usr_other'
    rendered.rerender(<Consumer label="agents" />)

    expect(screen.getByText('agents:')).toBeInTheDocument()
    expect(mockV1AgentsList).toHaveBeenCalledTimes(2)

    await act(async () => {
      nextUser.resolve({ data: [{ id: 'app_user_two' }] })
      await nextUser.promise
    })
    expect(await screen.findByText('agents:app_user_two')).toBeInTheDocument()
  })

  it('waits for the routed organization instead of exposing the previous org apps', async () => {
    mockV1AgentsList.mockResolvedValueOnce({ data: [{ id: 'app_a' }] })
    const rendered = render(<Consumer label="agents" />, { wrapper: Wrapper })
    await screen.findByText('agents:app_a')

    mockRouter.params.org_id = 'bravo'
    rendered.rerender(<Consumer label="agents" />)

    expect(screen.getByText('agents:')).toBeInTheDocument()
    expect(mockV1AgentsList).toHaveBeenCalledTimes(1)

    mockV1AgentsList.mockResolvedValueOnce({ data: [{ id: 'app_b' }] })
    mockAccount.organizationTools.organization = { id: 'org_b', name: 'bravo' }
    rendered.rerender(<Consumer label="agents" />)

    expect(await screen.findByText('agents:app_b')).toBeInTheDocument()
    expect(mockV1AgentsList).toHaveBeenCalledTimes(2)
    expect(mockV1AgentsList).toHaveBeenLastCalledWith({ organization_id: 'org_b' })
  })

  it('loads an app detail through the generated client', async () => {
    mockV1AgentsList.mockResolvedValue({ data: [] })
    mockV1AgentsDetail.mockResolvedValue({ data: { id: 'app_detail' } })
    render(<DetailConsumer />, { wrapper: Wrapper })

    fireEvent.click(screen.getByRole('button', { name: 'Load detail' }))

    expect(await screen.findByText('detail:app_detail')).toBeInTheDocument()
    expect(mockV1AgentsDetail).toHaveBeenCalledWith('app_detail')
  })
})
