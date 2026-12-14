import { act, render } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import ProjectChatGroup from './ProjectChatGroup'

const mocks = vi.hoisted(() => ({
  sessionOptions: [] as any[],
  taskOptions: [] as any[],
}))

vi.mock('@tanstack/react-query', async (importOriginal) => ({
  ...await importOriginal<typeof import('@tanstack/react-query')>(),
  useQueries: () => [],
}))

vi.mock('../../hooks/useLightTheme', () => ({ default: () => ({ isLight: false }) }))
vi.mock('../../hooks/useIsPhone', () => ({ default: () => false }))

vi.mock('../../services/sessionService', () => ({
  useListSessions: (...args: unknown[]) => {
    mocks.sessionOptions.push(args[5])
    return {
      data: { data: { sessions: [], totalCount: 0 } },
      isLoading: false,
      isFetching: false,
      isError: false,
    }
  },
}))

vi.mock('../../services/specTaskService', () => ({
  useSpecTasks: (options: any) => {
    mocks.taskOptions.push(options)
    return { data: [], isLoading: false, isFetching: false, isError: false }
  },
}))

vi.mock('../../services/projectService', () => ({
  useGetProjectRepositories: () => ({ data: [] }),
}))

let visibilityCallback: IntersectionObserverCallback
let observedElement: Element | undefined
let disconnectCount = 0

class StubIntersectionObserver implements IntersectionObserver {
  readonly root = null
  readonly rootMargin = '0px'
  readonly thresholds = [0]

  constructor(callback: IntersectionObserverCallback) {
    visibilityCallback = callback
  }

  disconnect() { disconnectCount += 1 }
  observe(target: Element) { observedElement = target }
  takeRecords(): IntersectionObserverEntry[] { return [] }
  unobserve() {}
}

const group = (query: string) => (
  <ProjectChatGroup
    orgId="org-one"
    project={{ id: 'project-one', name: 'Project One' }}
    collapsed={false}
    query={query}
    activeItemId=""
    relativeTimeNow={Date.now()}
    enabled
    organizationMembers={[]}
    archivingItemId={null}
    onToggle={vi.fn()}
    onOpenItem={vi.fn()}
    onOpenItemContextMenu={vi.fn()}
    onArchiveItem={vi.fn()}
  />
)

describe('ProjectChatGroup visibility after search', () => {
  beforeEach(() => {
    mocks.sessionOptions = []
    mocks.taskOptions = []
    observedElement = undefined
    disconnectCount = 0
    vi.stubGlobal('IntersectionObserver', StubIntersectionObserver)
  })

  afterEach(() => {
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
  })

  it('keeps observing a hidden search miss and loads after search clears', () => {
    const view = render(group('missing'))
    const wrapper = view.container.firstElementChild

    expect(wrapper).toBe(observedElement)
    expect(wrapper).toHaveStyle({ display: 'none' })

    view.rerender(group(''))

    expect(view.container.firstElementChild).toBe(wrapper)
    expect(disconnectCount).toBe(0)
    expect(mocks.sessionOptions.at(-1)?.enabled).toBe(false)

    act(() => visibilityCallback(
      [{ isIntersecting: true, target: wrapper } as IntersectionObserverEntry],
      {} as IntersectionObserver,
    ))

    expect(mocks.sessionOptions.at(-1)?.enabled).toBe(true)
    expect(mocks.taskOptions.at(-1)?.enabled).toBe(true)
  })
})
