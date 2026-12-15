import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { createTheme, ThemeProvider } from '@mui/material/styles'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import EmbeddedSessionView from './EmbeddedSessionView'
import { LongTranscriptServer } from '../../test/fixtures/longTranscript'

const state = vi.hoisted(() => ({
  server: null as unknown as LongTranscriptServer,
  interactionsDetail: vi.fn(),
}))

vi.mock('@tanstack/react-query', () => ({
  useQueryClient: () => ({ removeQueries: vi.fn() }),
}))
vi.mock('../../hooks/useAccount', () => ({
  default: () => ({ user: { id: 'user-1' }, serverConfig: {}, admin: false }),
}))
vi.mock('../../hooks/useApi', () => ({
  default: () => ({ getApiClient: () => ({ v1SessionsInteractionsDetail: state.interactionsDetail }) }),
}))
vi.mock('../../hooks/useLightTheme', () => ({
  default: () => ({ isDark: true, scrollbar: {} }),
}))
vi.mock('../../contexts/streaming', () => ({
  useStreaming: () => ({ NewInference: vi.fn() }),
}))
vi.mock('../../services/sessionService', () => ({
  GET_SESSION_QUERY_KEY: (id: string) => ['session', id],
  LIST_INTERACTIONS_QUERY_KEY: (id: string) => ['interactions', id],
  useGetSession: () => ({
    data: { data: { id: 'session-1', owner: 'user-1', config: {}, generation_id: 0 } },
    refetch: vi.fn(),
    error: null,
  }),
  // The polled newest page, read from the live fixture on every render.
  useListInteractions: (_id: string, page: number, perPage: number) => ({
    data: { data: state.server.page(page, perPage) },
  }),
  useListSessionSteps: () => ({ data: { data: [] } }),
}))
vi.mock('./Interaction', () => ({
  default: ({ interaction }: { interaction: { id: string } }) => (
    <div data-testid="interaction">{interaction.id}</div>
  ),
}))
vi.mock('./InteractionLiveStream', () => ({ default: () => null }))
vi.mock('./PausedBanner', () => ({ default: () => null }))
vi.mock('./ForkBadge', () => ({ default: () => null }))
vi.mock('./ChatTurnNavigator', () => ({ default: () => null }))

const renderedIds = () => screen.getAllByTestId('interaction').map((node) => node.textContent)

const renderView = () => {
  const view = render(
    <ThemeProvider theme={createTheme({ palette: { mode: 'dark' } })}>
      <EmbeddedSessionView sessionId="session-1" />
    </ThemeProvider>,
  )
  return () => view.rerender(
    <ThemeProvider theme={createTheme({ palette: { mode: 'dark' } })}>
      <EmbeddedSessionView sessionId="session-1" />
    </ThemeProvider>,
  )
}

describe('EmbeddedSessionView older history', () => {
  beforeEach(() => {
    state.server = new LongTranscriptServer(400)
    state.interactionsDetail.mockReset()
    state.interactionsDetail.mockImplementation((_id: string, query: { page: number; per_page: number }) =>
      Promise.resolve({ data: state.server.page(query.page, query.per_page) }))
    vi.stubGlobal('ResizeObserver', class { observe() {} disconnect() {} })
  })

  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('opens on the latest five turns of a 400-turn transcript', () => {
    renderView()
    expect(renderedIds()).toEqual(state.server.interactions.slice(-5).map((i) => i.id))
    expect(screen.getByRole('button', { name: 'Show 395 older messages' })).toBeInTheDocument()
  })

  it('pages older turns in without gaps or duplicates while replies arrive', async () => {
    const rerender = renderView()

    for (let load = 0; load < 3; load++) {
      // More replies than the five-turn live page holds land between loads;
      // turns that scroll out of that page must stay on screen.
      for (let reply = 0; reply < 7; reply++) {
        state.server.addTurns(1)
        rerender()
      }
      fireEvent.click(screen.getByRole('button', { name: /older messages/ }))
      await waitFor(() => expect(screen.queryByText('Loading...')).toBeNull())
    }

    const ids = renderedIds()
    expect(new Set(ids).size).toBe(ids.length)
    const all = state.server.interactions.map((i) => i.id)
    expect(ids).toEqual(all.slice(all.length - ids.length))
    expect(ids.length).toBeGreaterThan(5 + 21)
  })

  it('fetches the turns in between when more replies land than one poll shows', async () => {
    const rerender = renderView()
    fireEvent.click(screen.getByRole('button', { name: /older messages/ }))
    await waitFor(() => expect(renderedIds()).toHaveLength(10))

    state.server.addTurns(12)
    rerender()

    const all = state.server.interactions.map((i) => i.id)
    await waitFor(() => expect(renderedIds()).toEqual(all.slice(all.length - 22)))
  })

  it('keeps loaded history when a burst outruns many pages', async () => {
    const rerender = renderView()
    fireEvent.click(screen.getByRole('button', { name: /older messages/ }))
    await waitFor(() => expect(renderedIds()).toHaveLength(10))

    state.server.addTurns(120)
    rerender()

    const all = state.server.interactions.map((i) => i.id)
    await waitFor(() => expect(renderedIds()).toEqual(all.slice(all.length - 130)))
  })

  it('shows the newest turns below a retry marker when the gap cannot be fetched', async () => {
    const rerender = renderView()
    fireEvent.click(screen.getByRole('button', { name: /older messages/ }))
    await waitFor(() => expect(renderedIds()).toHaveLength(10))
    const all = () => state.server.interactions.map((i) => i.id)
    const loaded = all().slice(-10)

    state.interactionsDetail.mockRejectedValue(new Error('network'))
    state.server.addTurns(12)
    rerender()

    const retry = await screen.findByRole('button', { name: "Some messages couldn't load. Retry" })
    expect(renderedIds()).toEqual([...loaded, ...all().slice(-5)])
    expect(screen.getByRole('button', { name: /older messages/ })).toBeDisabled()

    // Re-rendering the same newest page does not request the gap again.
    const attempts = state.interactionsDetail.mock.calls.length
    rerender()
    rerender()
    expect(state.interactionsDetail.mock.calls.length).toBe(attempts)

    state.interactionsDetail.mockImplementation((_id: string, query: { page: number; per_page: number }) =>
      Promise.resolve({ data: state.server.page(query.page, query.per_page) }))
    await act(async () => { fireEvent.click(retry) })
    await waitFor(() => expect(renderedIds()).toEqual(all().slice(-22)))
    expect(screen.queryByRole('button', { name: /couldn't load/ })).toBeNull()
  })

  it('offers a retry when loading older turns fails', async () => {
    renderView()
    state.interactionsDetail.mockRejectedValueOnce(new Error('network'))

    fireEvent.click(screen.getByRole('button', { name: /older messages/ }))
    const retry = await screen.findByRole('button', { name: "Couldn't load older messages. Retry" })

    await act(async () => { fireEvent.click(retry) })
    await waitFor(() => expect(renderedIds()).toHaveLength(10))
    expect(screen.getByRole('button', { name: 'Show 390 older messages' })).toBeInTheDocument()
  })
})
