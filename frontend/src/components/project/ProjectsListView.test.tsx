import { act, render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const queryCalls = vi.hoisted(() => new Map<string, boolean | undefined>())
const queryResults = vi.hoisted(() => new Map<string, {
  data?: Array<{ total_tokens?: number }>
  isLoading: boolean
  isError: boolean
}>())

vi.mock('../../services/projectService', () => ({
  useGetProjectUsage: (projectId: string, options?: { enabled?: boolean }) => {
    queryCalls.set(projectId, options?.enabled)
    return queryResults.get(projectId) || { data: undefined, isLoading: false, isError: false }
  },
}))

vi.mock('../../hooks/useLightTheme', () => ({
  default: () => ({ isLight: false }),
}))

vi.mock('./CreateProjectButton', () => ({ default: () => null }))
vi.mock('../system/PageSectionHeader', () => ({ default: () => null }))
vi.mock('../usage/UsageSparkline', () => ({
  default: () => null,
  formatNumber: (value: number) => String(value),
}))

import ProjectsListView from './ProjectsListView'
import type { TypesProject } from '../../services'

type ObservedElement = {
  callback: IntersectionObserverCallback
  observer: IntersectionObserver
}

const observed = new Map<Element, ObservedElement>()

class StubIntersectionObserver implements IntersectionObserver {
  readonly root = null
  readonly rootMargin = '0px'
  readonly thresholds = [0]

  constructor(private callback: IntersectionObserverCallback) {}

  disconnect() {}
  takeRecords(): IntersectionObserverEntry[] { return [] }
  unobserve(target: Element) { observed.delete(target) }
  observe(target: Element) {
    observed.set(target, { callback: this.callback, observer: this })
  }
}

const setVisible = (target: Element, isIntersecting: boolean) => {
  const registration = observed.get(target)
  if (!registration) throw new Error('Element is not observed')
  registration.callback(
    [{ isIntersecting, target } as IntersectionObserverEntry],
    registration.observer,
  )
}

describe('ProjectsListView project usage loading', () => {
  beforeEach(() => {
    queryCalls.clear()
    queryResults.clear()
    observed.clear()
    globalThis.IntersectionObserver = StubIntersectionObserver
  })

  it('only loads usage for visible project cards', () => {
    const projects = [
      { id: 'project-1', name: 'First' },
      { id: 'project-2', name: 'Second' },
      { id: 'project-3', name: 'Third' },
    ] as TypesProject[]

    const rendered = render(
      <ProjectsListView
        projects={projects}
        error={null}
        isLoading={false}
        page={1}
        onPageChange={() => {}}
        filteredProjects={projects}
        paginatedProjects={projects}
        totalPages={1}
        onViewProject={() => {}}
        onMenuOpen={() => {}}
        onNavigateToSettings={() => {}}
        onCreateEmpty={() => {}}
        onCreateFromSample={async () => {}}
        sampleProjects={[]}
        isCreating={false}
      />,
    )

    expect(observed.size).toBe(3)
    expect(queryCalls).toEqual(new Map([
      ['project-1', false],
      ['project-2', false],
      ['project-3', false],
    ]))

    const second = rendered.container.querySelector('[data-project-id="project-2"]')!
    act(() => setVisible(second, true))

    expect(queryCalls.get('project-1')).toBe(false)
    expect(queryCalls.get('project-2')).toBe(true)
    expect(queryCalls.get('project-3')).toBe(false)
  })

  it('shows an explicit unavailable state when usage loading fails', () => {
    const projects = [{ id: 'project-error', name: 'Broken Usage' }] as TypesProject[]
    queryResults.set('project-error', {
      data: undefined,
      isLoading: false,
      isError: true,
    })

    const rendered = render(
      <ProjectsListView
        projects={projects}
        error={null}
        isLoading={false}
        page={1}
        onPageChange={() => {}}
        filteredProjects={projects}
        paginatedProjects={projects}
        totalPages={1}
        onViewProject={() => {}}
        onMenuOpen={() => {}}
        onNavigateToSettings={() => {}}
        onCreateEmpty={() => {}}
        onCreateFromSample={async () => {}}
        sampleProjects={[]}
        isCreating={false}
      />,
    )

    expect(rendered.getByText('Usage unavailable')).toBeInTheDocument()
    expect(rendered.container.querySelector('.MuiSkeleton-root')).toBeNull()
    expect(rendered.queryByText('tokens')).not.toBeInTheDocument()
  })

  it('does not display projects before their pin order is available', () => {
    const projects = [
      { id: 'project-pinned', name: 'Pinned project' },
      { id: 'project-other', name: 'Other project' },
    ] as TypesProject[]
    const commonProps = {
      projects,
      error: null,
      page: 0,
      onPageChange: () => {},
      totalPages: 1,
      onViewProject: () => {},
      onMenuOpen: () => {},
      onNavigateToSettings: () => {},
      onCreateEmpty: () => {},
      onCreateFromSample: async () => {},
      sampleProjects: [],
      isCreating: false,
    }
    const rendered = render(
      <ProjectsListView
        {...commonProps}
        isLoading
        filteredProjects={projects}
        paginatedProjects={projects}
      />,
    )

    expect(screen.getByLabelText('Loading projects')).toBeInTheDocument()
    expect(screen.queryByText('Pinned project')).not.toBeInTheDocument()
    expect(screen.queryByText('Other project')).not.toBeInTheDocument()

    rendered.rerender(
      <ProjectsListView
        {...commonProps}
        isLoading={false}
        filteredProjects={[projects[1]]}
        paginatedProjects={[projects[1]]}
        pinnedProjectIds={['project-pinned']}
      />,
    )

    expect(screen.queryByLabelText('Loading projects')).not.toBeInTheDocument()
    expect(screen.getByText('Pinned')).toBeInTheDocument()
    expect(screen.getByText('Pinned project')).toBeInTheDocument()
    expect(screen.getByText('Other project')).toBeInTheDocument()
  })
})
