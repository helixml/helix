import { act, fireEvent, render, screen } from '@testing-library/react'
import { createTheme, ThemeProvider } from '@mui/material/styles'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import EmbeddedSessionView from './EmbeddedSessionView'

const resizeCallbacks = new Map<Element, ResizeObserverCallback>()

// Who is viewing, and the latest turn's state; tests that care set them.
const viewer = vi.hoisted(() => ({ userId: 'user-1', interactionState: 'complete', empty: false }))

vi.mock('@tanstack/react-query', () => ({
  useQueryClient: () => ({ removeQueries: vi.fn() }),
}))

vi.mock('../../hooks/useAccount', () => ({
  default: () => ({ user: { id: viewer.userId }, serverConfig: {}, admin: false }),
}))

vi.mock('../../hooks/useApi', () => ({
  default: () => ({ getApiClient: () => ({}) }),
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
    data: { data: { id: 'session-1', owner: 'user-1', config: {} } },
    refetch: vi.fn(),
    error: null,
  }),
  useListInteractions: () => ({
    data: {
      data: {
        interactions: viewer.empty ? [] : [{
          id: 'interaction-1',
          state: viewer.interactionState,
          prompt_message: 'Hello',
          response_message: 'Hi',
        }],
        totalPages: 1,
        totalCount: viewer.empty ? 0 : 1,
      },
    },
  }),
  useListSessionSteps: () => ({ data: { data: [] } }),
}))

vi.mock('./Interaction', () => ({
  default: ({ children }: { children?: React.ReactNode }) => <div data-testid="interaction">Interaction{children}</div>,
}))
vi.mock('./InteractionLiveStream', () => ({ default: () => <div data-testid="live-stream" /> }))
vi.mock('./PausedBanner', () => ({ default: () => null }))
vi.mock('./ForkBadge', () => ({ default: () => null }))
vi.mock('./ChatTurnNavigator', () => ({
  default: () => <div data-testid="chat-turn-navigator" />,
}))

const triggerResize = (element: Element, height: number) => {
  const callback = resizeCallbacks.get(element)
  if (!callback) throw new Error('Element is not being observed')
  callback([
    { target: element, contentRect: { height } } as unknown as ResizeObserverEntry,
  ], {} as ResizeObserver)
}

const setScrollGeometry = (
  element: HTMLElement,
  geometry: { scrollTop: number; scrollHeight: number; clientHeight: number },
) => {
  Object.defineProperties(element, {
    scrollTop: { configurable: true, writable: true, value: geometry.scrollTop },
    scrollHeight: { configurable: true, writable: true, value: geometry.scrollHeight },
    clientHeight: { configurable: true, writable: true, value: geometry.clientHeight },
  })
}

describe('EmbeddedSessionView follow-latest behavior', () => {
  beforeEach(() => {
    resizeCallbacks.clear()
    vi.useFakeTimers()
    vi.stubGlobal('ResizeObserver', class {
      constructor(private readonly callback: ResizeObserverCallback) {}
      observe(element: Element) {
        resizeCallbacks.set(element, this.callback)
      }
      disconnect() {}
    })
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  const renderView = () => {
    render(
      <ThemeProvider theme={createTheme({ palette: { mode: 'dark' } })}>
        <EmbeddedSessionView sessionId="session-1" />
      </ThemeProvider>,
    )

    const scrollContainer = document.querySelector<HTMLElement>('[data-session-scroll-container]')!
    const content = scrollContainer.firstElementChild as HTMLElement
    setScrollGeometry(scrollContainer, {
      scrollTop: 800,
      scrollHeight: 1000,
      clientHeight: 200,
    })
    act(() => {
      vi.runOnlyPendingTimers()
      triggerResize(content, 1000)
      triggerResize(scrollContainer, 200)
    })
    return { scrollContainer, content }
  }

  it('stays pinned when the composer queue shrinks the chat viewport', () => {
    const { scrollContainer, content } = renderView()

    setScrollGeometry(scrollContainer, {
      scrollTop: 800,
      scrollHeight: 1000,
      clientHeight: 100,
    })
    fireEvent.scroll(scrollContainer)
    act(() => triggerResize(scrollContainer, 100))

    expect(scrollContainer.scrollTop).toBe(1000)

    Object.defineProperty(scrollContainer, 'scrollHeight', {
      configurable: true,
      writable: true,
      value: 1050,
    })
    act(() => triggerResize(content, 1050))

    expect(scrollContainer.scrollTop).toBe(1050)
    expect(screen.queryByRole('button', { name: 'Jump to latest' })).not.toBeInTheDocument()
  })

  it('still pauses following after an explicit upward scroll', () => {
    const { scrollContainer, content } = renderView()

    fireEvent.wheel(scrollContainer, { deltaY: -40 })
    Object.defineProperty(scrollContainer, 'scrollTop', {
      configurable: true,
      writable: true,
      value: 650,
    })
    fireEvent.scroll(scrollContainer)
    Object.defineProperty(scrollContainer, 'scrollHeight', {
      configurable: true,
      writable: true,
      value: 1050,
    })
    act(() => triggerResize(content, 1050))

    expect(scrollContainer.scrollTop).toBe(650)
    expect(screen.getByRole('button', { name: 'Jump to latest' })).toBeInTheDocument()
  })

  it('pauses following after a small upward scroll that stays near the bottom', () => {
    const { scrollContainer, content } = renderView()

    fireEvent.wheel(scrollContainer, { deltaY: -30 })
    setScrollGeometry(scrollContainer, { scrollTop: 770, scrollHeight: 1000, clientHeight: 200 })
    fireEvent.scroll(scrollContainer)

    setScrollGeometry(scrollContainer, { scrollTop: 770, scrollHeight: 1050, clientHeight: 200 })
    act(() => triggerResize(content, 1050))

    expect(scrollContainer.scrollTop).toBe(770)
    expect(screen.getByRole('button', { name: 'Jump to latest' })).toBeInTheDocument()
  })

  it('pauses following after a keyboard scroll up', () => {
    const { scrollContainer, content } = renderView()

    fireEvent.keyDown(scrollContainer, { key: 'ArrowUp' })
    setScrollGeometry(scrollContainer, { scrollTop: 760, scrollHeight: 1000, clientHeight: 200 })
    fireEvent.scroll(scrollContainer)

    setScrollGeometry(scrollContainer, { scrollTop: 760, scrollHeight: 1050, clientHeight: 200 })
    act(() => triggerResize(content, 1050))

    expect(scrollContainer.scrollTop).toBe(760)
  })

  it('keeps following when a clicked disclosure shrinks the content', () => {
    const { scrollContainer, content } = renderView()

    fireEvent.pointerDown(scrollContainer)
    fireEvent.pointerUp(scrollContainer)
    setScrollGeometry(scrollContainer, { scrollTop: 700, scrollHeight: 900, clientHeight: 200 })
    fireEvent.scroll(scrollContainer)
    act(() => triggerResize(content, 900))

    setScrollGeometry(scrollContainer, { scrollTop: 700, scrollHeight: 1000, clientHeight: 200 })
    act(() => triggerResize(content, 1000))

    expect(scrollContainer.scrollTop).toBe(1000)
  })

  it('does not show the jump pill while paused but visually at the bottom', () => {
    const { scrollContainer, content } = renderView()

    fireEvent.wheel(scrollContainer, { deltaY: -30 })
    setScrollGeometry(scrollContainer, { scrollTop: 0, scrollHeight: 200, clientHeight: 200 })
    act(() => triggerResize(content, 1100))

    expect(screen.queryByRole('button', { name: 'Jump to latest' })).not.toBeInTheDocument()
  })

  it('resumes following when the user scrolls back down to the bottom', () => {
    const { scrollContainer, content } = renderView()

    fireEvent.wheel(scrollContainer, { deltaY: -30 })
    setScrollGeometry(scrollContainer, { scrollTop: 770, scrollHeight: 1000, clientHeight: 200 })
    fireEvent.scroll(scrollContainer)

    fireEvent.wheel(scrollContainer, { deltaY: 30 })
    setScrollGeometry(scrollContainer, { scrollTop: 800, scrollHeight: 1000, clientHeight: 200 })
    fireEvent.scroll(scrollContainer)

    setScrollGeometry(scrollContainer, { scrollTop: 800, scrollHeight: 1050, clientHeight: 200 })
    act(() => triggerResize(content, 1050))

    expect(scrollContainer.scrollTop).toBe(1050)
    expect(screen.queryByRole('button', { name: 'Jump to latest' })).not.toBeInTheDocument()
  })
})

describe('EmbeddedSessionView turn navigator visibility', () => {
  beforeEach(() => {
    vi.stubGlobal('ResizeObserver', class {
      observe() {}
      disconnect() {}
    })
  })

  afterEach(() => {
    vi.unstubAllGlobals()
  })

  const renderView = (minimal?: boolean) =>
    render(
      <ThemeProvider theme={createTheme({ palette: { mode: 'dark' } })}>
        <EmbeddedSessionView sessionId="session-1" minimal={minimal} />
      </ThemeProvider>,
    )

  it('renders the turn navigator in the full app', () => {
    renderView()
    expect(screen.getByTestId('chat-turn-navigator')).toBeInTheDocument()
  })

  it('hides the turn navigator in the minimal embed', () => {
    renderView(true)
    expect(screen.queryByTestId('chat-turn-navigator')).not.toBeInTheDocument()
  })
})

// Someone other than the owner — a teammate, or the embed of a bot run by
// another person — must see a live turn stream in with its spinner, not just
// the owner. Before, they got only the polled text, in jumps.
describe('EmbeddedSessionView live reply for every viewer', () => {
  beforeEach(() => {
    vi.stubGlobal('ResizeObserver', class {
      observe() {}
      disconnect() {}
    })
  })

  afterEach(() => {
    vi.unstubAllGlobals()
    viewer.userId = 'user-1'
    viewer.interactionState = 'complete'
  })

  const renderView = () =>
    render(
      <ThemeProvider theme={createTheme({ palette: { mode: 'dark' } })}>
        <EmbeddedSessionView sessionId="session-1" />
      </ThemeProvider>,
    )

  it('streams a live turn to a viewer who is not the owner', () => {
    viewer.userId = 'user-2'
    viewer.interactionState = 'waiting'
    renderView()
    expect(screen.getByTestId('live-stream')).toBeInTheDocument()
  })

  it('streams a live turn to its owner', () => {
    viewer.interactionState = 'waiting'
    renderView()
    expect(screen.getByTestId('live-stream')).toBeInTheDocument()
  })

  it('does not stream a finished turn', () => {
    viewer.userId = 'user-2'
    renderView()
    expect(screen.queryByTestId('live-stream')).not.toBeInTheDocument()
  })
})

describe('EmbeddedSessionView empty session', () => {
  afterEach(() => {
    viewer.empty = false
  })

  it('still shows action cards before the first message', () => {
    viewer.empty = true
    render(
      <ThemeProvider theme={createTheme({ palette: { mode: 'dark' } })}>
        <EmbeddedSessionView sessionId="session-1" trailingContent={<div data-testid="completion-card" />} />
      </ThemeProvider>,
    )
    expect(screen.getByText(/No messages yet/)).toBeInTheDocument()
    expect(screen.getByTestId('completion-card')).toBeInTheDocument()
  })
})
