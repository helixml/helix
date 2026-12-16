import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { TypesSpecTaskStatus } from '../../api/api'
import type { SpecTask } from '../../services/specTaskService'
import ProjectChatGroup from './ProjectChatGroup'

const mocks = vi.hoisted(() => ({
  emptySessions: false,
  isPhone: false,
  isVisible: true,
  tasks: [] as SpecTask[],
  sessionOptions: [] as any[],
  taskOptions: [] as any[],
  isFetching: false,
  isPlaceholderData: false,
}))

vi.mock('@tanstack/react-query', async (importOriginal) => ({
  ...await importOriginal<typeof import('@tanstack/react-query')>(),
  useQueries: () => [],
}))

vi.mock('../../hooks/useLightTheme', () => ({
  default: () => ({ isLight: false }),
}))

vi.mock('../../hooks/useIsPhone', () => ({
  default: () => mocks.isPhone,
}))

vi.mock('../../hooks/useElementVisibility', () => ({
  default: () => ({ elementRef: vi.fn(), isVisible: mocks.isVisible }),
}))

vi.mock('../../services/sessionService', () => ({
  useListSessions: (...args: unknown[]) => {
    const pageSize = args[4] as number
    mocks.sessionOptions.push(args[5])
    const sessions = mocks.emptySessions
      ? []
      : Array.from({ length: pageSize }, (_, index) => ({
        session_id: `session-${index + 1}`,
        metadata: { project_id: args[2] },
        name: `Session ${index + 1}`,
        updated: new Date(Date.UTC(2026, 7, 6, 12, 0, -index)).toISOString(),
      }))
    return {
      data: { data: { sessions, totalCount: mocks.emptySessions ? 0 : 40 } },
      isLoading: false,
      isFetching: mocks.isFetching,
      isPlaceholderData: mocks.isPlaceholderData,
      isError: false,
    }
  },
}))

vi.mock('../../services/specTaskService', () => ({
  useSpecTasks: (options: any) => {
    mocks.taskOptions.push(options)
    return {
      data: mocks.tasks,
      isLoading: false,
      isFetching: false,
      isError: false,
    }
  },
}))

vi.mock('../../services/projectService', () => ({
  useGetProjectRepositories: () => ({ data: [] }),
}))

afterEach(() => {
  mocks.emptySessions = false
  mocks.isPhone = false
  mocks.isVisible = true
  mocks.tasks = []
  mocks.sessionOptions = []
  mocks.taskOptions = []
  mocks.isFetching = false
  mocks.isPlaceholderData = false
})

const renderEmptyProject = (collapsed = false) => render(
  <ProjectChatGroup
    orgId="org-one"
    project={{ id: 'project-one', name: 'Empty project' }}
    collapsed={collapsed}
    query=""
    activeItemId=""
    relativeTimeNow={Date.now()}
    enabled
    participantIds={[]}
    organizationMembers={[]}
    archivingItemId={null}
    onToggle={vi.fn()}
    onNewTask={vi.fn()}
    onOpenItem={vi.fn()}
    onOpenItemContextMenu={vi.fn()}
    onArchiveItem={vi.fn()}
  />,
)

const renderAccessibleEmptyProject = (archived = false) => render(
  <ProjectChatGroup
    orgId="org-one"
    project={{ id: 'project-one', name: 'Accessible empty project', user_id: 'project-owner' }}
    collapsed={false}
    query=""
    activeItemId=""
    relativeTimeNow={Date.now()}
    enabled
    participantIds={[]}
    organizationMembers={[]}
    currentUser={{ id: 'project-member' }}
    archived={archived}
    archivingItemId={null}
    onToggle={vi.fn()}
    onNewTask={vi.fn()}
    onOpenItem={vi.fn()}
    onOpenItemContextMenu={vi.fn()}
    onArchiveItem={vi.fn()}
  />,
)

const renderUserFilteredProject = (ownerId?: string) => render(
  <ProjectChatGroup
    orgId="org-one"
    project={{ id: 'project-one', name: 'User filtered project' }}
    collapsed={false}
    query=""
    activeItemId=""
    relativeTimeNow={Date.now()}
    enabled
    allMembers
    ownerId={ownerId}
    organizationMembers={[]}
    archivingItemId={null}
    onToggle={vi.fn()}
    onNewTask={vi.fn()}
    onOpenItem={vi.fn()}
    onOpenItemContextMenu={vi.fn()}
    onArchiveItem={vi.fn()}
  />,
)

describe('ProjectChatGroup', () => {
  it('shows an expanded empty project the user can access', async () => {
    mocks.emptySessions = true
    renderEmptyProject()

    await waitFor(() => expect(screen.getByText('Empty project')).toBeInTheDocument())
  })

  it('shows a collapsed empty project without querying its items', async () => {
    mocks.emptySessions = true
    renderEmptyProject(true)

    await waitFor(() => expect(screen.getByText('Empty project')).toBeInTheDocument())
    expect(mocks.sessionOptions.at(-1)?.enabled).toBe(false)
    expect(mocks.taskOptions.at(-1)?.enabled).toBe(false)
  })

  it('shows an empty project owned by another user when the current user has access', async () => {
    mocks.emptySessions = true
    renderAccessibleEmptyProject()

    await waitFor(() => expect(screen.getByText('Accessible empty project')).toBeInTheDocument())
  })

  it('keeps a server-filtered archived project mounted while its items are empty', async () => {
    mocks.emptySessions = true
    renderAccessibleEmptyProject(true)

    await waitFor(() => expect(screen.getByText('Accessible empty project')).toBeInTheDocument())
  })

  it('queries one member\'s chats and tasks when a user filter is set', () => {
    renderUserFilteredProject('user-one')

    const sessionsOptions = mocks.sessionOptions.at(-1)
    expect(sessionsOptions?.ownerId).toBe('user-one')
    expect(sessionsOptions?.allMembers).toBeFalsy()
    expect(mocks.taskOptions.at(-1)?.participantIds).toEqual(['user-one'])
  })

  it('queries everyone when no user filter is set', () => {
    renderUserFilteredProject(undefined)

    const sessionsOptions = mocks.sessionOptions.at(-1)
    expect(sessionsOptions?.ownerId).toBeUndefined()
    expect(sessionsOptions?.allMembers).toBe(true)
    expect(mocks.taskOptions.at(-1)?.participantIds).toBeUndefined()
  })

  it('keeps a server-filtered user project mounted while its items are empty', async () => {
    mocks.emptySessions = true
    renderUserFilteredProject('user-one')

    await waitFor(() => expect(screen.getByText('User filtered project')).toBeInTheDocument())
  })

  it('does not query a collapsed group', async () => {
    renderEmptyProject(true)

    expect(mocks.sessionOptions.every((options) => options.enabled === false)).toBe(true)
    expect(mocks.taskOptions.at(-1)?.enabled).toBe(false)
  })

  it('does not query an expanded project until it is visible', () => {
    mocks.isVisible = false
    const view = renderEmptyProject(false)

    expect(mocks.sessionOptions.at(-1)?.enabled).toBe(false)
    expect(mocks.taskOptions.at(-1)?.enabled).toBe(false)

    mocks.isVisible = true
    view.rerender(
      <ProjectChatGroup
        orgId="org-one"
        project={{ id: 'project-one', name: 'Empty project' }}
        collapsed={false}
        query=""
        activeItemId=""
        relativeTimeNow={Date.now()}
        enabled
        participantIds={[]}
        organizationMembers={[]}
        archivingItemId={null}
        onToggle={vi.fn()}
        onOpenItem={vi.fn()}
        onOpenItemContextMenu={vi.fn()}
        onArchiveItem={vi.fn()}
      />,
    )

    expect(mocks.sessionOptions.at(-1)?.enabled).toBe(true)
    expect(mocks.taskOptions.at(-1)?.enabled).toBe(true)
  })

  it('queries once expanded', () => {
    renderEmptyProject(false)

    expect(mocks.sessionOptions.some((options) => options.enabled === true)).toBe(true)
    expect(mocks.taskOptions.some((options) => options.enabled === true)).toBe(true)
  })

  it('shows no item count, because a group only ever holds the page it fetched', () => {
    renderEmptyProject(false)

    expect(screen.queryByText('6+')).not.toBeInTheDocument()
    expect(screen.queryByText('7')).not.toBeInTheDocument()
  })

  it('opens the item context menu without navigating', () => {
    const onOpenItem = vi.fn()
    const onOpenItemContextMenu = vi.fn()
    render(
      <ProjectChatGroup
        orgId="org-test"
        project={{ id: 'project-test', name: 'Project Test' }}
        collapsed={false}
        query=""
        activeItemId=""
        relativeTimeNow={Date.UTC(2026, 7, 6, 12, 0)}
        enabled
        participantIds={[]}
        organizationMembers={[]}
        archivingItemId={null}
        onToggle={vi.fn()}
        onOpenItem={onOpenItem}
        onOpenItemContextMenu={onOpenItemContextMenu}
        onArchiveItem={vi.fn()}
      />,
    )

    const row = screen.getByText('Session 1').closest('[role="button"]')
    expect(row).not.toBeNull()
    fireEvent.contextMenu(row!)

    expect(onOpenItemContextMenu).toHaveBeenCalledWith(
      expect.anything(),
      expect.objectContaining({ id: 'session-1', kind: 'session' }),
    )
    expect(onOpenItem).not.toHaveBeenCalled()
  })

  it('opens the project context menu without collapsing the group', () => {
    const onToggle = vi.fn()
    const onOpenProjectContextMenu = vi.fn()
    render(
      <ProjectChatGroup
        orgId="org-test"
        project={{ id: 'project-test', name: 'Project Test' }}
        collapsed={false}
        query=""
        activeItemId=""
        relativeTimeNow={Date.UTC(2026, 7, 6, 12, 0)}
        enabled
        participantIds={[]}
        organizationMembers={[]}
        archivingItemId={null}
        onToggle={onToggle}
        onOpenItem={vi.fn()}
        onOpenItemContextMenu={vi.fn()}
        onOpenProjectContextMenu={onOpenProjectContextMenu}
        onArchiveItem={vi.fn()}
      />,
    )

    fireEvent.contextMenu(screen.getByRole('button', { name: 'Project Test' }))

    expect(onOpenProjectContextMenu).toHaveBeenCalledWith(
      expect.anything(),
      expect.objectContaining({ id: 'project-test' }),
    )
    expect(onToggle).not.toHaveBeenCalled()
  })

  it('starts a new chat when the project name is clicked, rather than collapsing', () => {
    const onToggle = vi.fn()
    const onNewTask = vi.fn()
    render(
      <ProjectChatGroup
        orgId="org-test"
        project={{ id: 'project-test', name: 'Project Test' }}
        collapsed={false}
        query=""
        activeItemId=""
        relativeTimeNow={Date.UTC(2026, 7, 6, 12, 0)}
        enabled
        participantIds={[]}
        organizationMembers={[]}
        archivingItemId={null}
        onToggle={onToggle}
        onNewTask={onNewTask}
        onOpenItem={vi.fn()}
        onOpenItemContextMenu={vi.fn()}
        onArchiveItem={vi.fn()}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'New task in Project Test' }))

    expect(onNewTask).toHaveBeenCalled()
    expect(onToggle).not.toHaveBeenCalled()
  })

  it('always shows the new chat affordance', () => {
    renderEmptyProject()

    expect(screen.getByText('New')).toHaveStyle({ opacity: '1' })
  })

  it('opens project actions without starting a chat or collapsing', () => {
    const onToggle = vi.fn()
    const onNewTask = vi.fn()
    const onOpenProjectContextMenu = vi.fn()
    render(
      <ProjectChatGroup
        orgId="org-test"
        project={{ id: 'project-test', name: 'Project Test' }}
        collapsed={false}
        query=""
        activeItemId=""
        relativeTimeNow={Date.UTC(2026, 7, 6, 12, 0)}
        enabled
        participantIds={[]}
        organizationMembers={[]}
        archivingItemId={null}
        onToggle={onToggle}
        onNewTask={onNewTask}
        onOpenItem={vi.fn()}
        onOpenItemContextMenu={vi.fn()}
        onOpenProjectContextMenu={onOpenProjectContextMenu}
        onArchiveItem={vi.fn()}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'More actions for Project Test' }))

    expect(onOpenProjectContextMenu).toHaveBeenCalledOnce()
    expect(onNewTask).not.toHaveBeenCalled()
    expect(onToggle).not.toHaveBeenCalled()
  })

  it('opens project actions from the mobile three-dots button', () => {
    mocks.isPhone = true
    const onOpenProjectContextMenu = vi.fn()
    render(
      <ProjectChatGroup
        orgId="org-test"
        project={{ id: 'project-test', name: 'Project Test' }}
        collapsed
        query=""
        activeItemId=""
        relativeTimeNow={Date.UTC(2026, 7, 6, 12, 0)}
        enabled
        participantIds={[]}
        organizationMembers={[]}
        archivingItemId={null}
        onToggle={vi.fn()}
        onOpenItem={vi.fn()}
        onOpenItemContextMenu={vi.fn()}
        onOpenProjectContextMenu={onOpenProjectContextMenu}
        onArchiveItem={vi.fn()}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'More actions for Project Test' }))

    expect(onOpenProjectContextMenu).toHaveBeenCalledWith(
      expect.anything(),
      expect.objectContaining({ id: 'project-test' }),
    )
  })

  it('collapses from the chevron, and only from the chevron', () => {
    const onToggle = vi.fn()
    const onNewTask = vi.fn()
    render(
      <ProjectChatGroup
        orgId="org-test"
        project={{ id: 'project-test', name: 'Project Test' }}
        collapsed={false}
        query=""
        activeItemId=""
        relativeTimeNow={Date.UTC(2026, 7, 6, 12, 0)}
        enabled
        participantIds={[]}
        organizationMembers={[]}
        archivingItemId={null}
        onToggle={onToggle}
        onNewTask={onNewTask}
        onOpenItem={vi.fn()}
        onOpenItemContextMenu={vi.fn()}
        onArchiveItem={vi.fn()}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Collapse Project Test' }))

    expect(onToggle).toHaveBeenCalledTimes(1)
    expect(onNewTask).not.toHaveBeenCalled()
  })

  it('keeps the name collapsing an archived group, which has no new task', () => {
    const onToggle = vi.fn()
    render(
      <ProjectChatGroup
        orgId="org-test"
        project={{ id: 'project-test', name: 'Project Test' }}
        collapsed={false}
        query=""
        activeItemId=""
        relativeTimeNow={Date.UTC(2026, 7, 6, 12, 0)}
        enabled
        archived
        participantIds={[]}
        organizationMembers={[]}
        archivingItemId={null}
        onToggle={onToggle}
        onOpenItem={vi.fn()}
        onOpenItemContextMenu={vi.fn()}
        onArchiveItem={vi.fn()}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Project Test' }))

    expect(onToggle).toHaveBeenCalledTimes(1)
  })

  it('shows a pin indicator next to a pinned chat', () => {
    render(
      <ProjectChatGroup
        orgId="org-test"
        project={{ id: 'project-test', name: 'Project Test' }}
        collapsed={false}
        query=""
        activeItemId=""
        relativeTimeNow={Date.UTC(2026, 7, 6, 12, 0)}
        enabled
        participantIds={[]}
        organizationMembers={[]}
        pinnedChats={[{
          id: 'session-1',
          kind: 'session',
          project_id: 'project-test',
          pinned_at: '2026-08-06T11:00:00Z',
        }]}
        archivingItemId={null}
        onToggle={vi.fn()}
        onOpenItem={vi.fn()}
        onOpenItemContextMenu={vi.fn()}
        onArchiveItem={vi.fn()}
      />,
    )

    expect(screen.getByLabelText('Pinned')).toBeInTheDocument()
  })
})

describe('ProjectChatGroup archived mode', () => {
  it('requests archived rows and offers to restore them', () => {
    const onArchiveItem = vi.fn()
    mocks.tasks = [{
      id: 'archived-task',
      project_id: 'project-one',
      name: 'Archived task',
      status: TypesSpecTaskStatus.TaskStatusDone,
      status_updated_at: '2026-08-05T10:00:00Z',
    }]

    render(
      <ProjectChatGroup
        orgId="org-one"
        project={{ id: 'project-one', name: 'Empty project' }}
        collapsed={false}
        query=""
        activeItemId=""
        relativeTimeNow={Date.UTC(2026, 7, 6, 12, 0)}
        enabled
        participantIds={[]}
        organizationMembers={[]}
        archived
        archivingItemId={null}
        onToggle={vi.fn()}
        onOpenItem={vi.fn()}
        onOpenItemContextMenu={vi.fn()}
        onArchiveItem={onArchiveItem}
      />,
    )

    expect(mocks.sessionOptions.every((options) => options.archived === true)).toBe(true)
    expect(mocks.taskOptions.every((options) => options.archivedOnly === true)).toBe(true)
    // Archived rows must never keep polling in the background.
    expect(mocks.taskOptions.every((options) => options.refetchInterval === false)).toBe(true)

    fireEvent.click(screen.getByRole('button', { name: 'Unarchive task Archived task' }))
    expect(onArchiveItem).toHaveBeenCalledOnce()
    expect(screen.queryByRole('button', { name: /^Archive task/ })).not.toBeInTheDocument()
  })
})

describe('ProjectChatGroup pagination', () => {
  const renderPaginatedProject = () => render(
    <ProjectChatGroup
      orgId="org-test"
      project={{ id: 'project-test', name: 'Project Test' }}
      collapsed={false}
      query=""
      activeItemId=""
      relativeTimeNow={Date.UTC(2026, 7, 6, 12, 0)}
      enabled
      participantIds={[]}
      organizationMembers={[]}
      archivingItemId={null}
      onToggle={vi.fn()}
      onOpenItem={vi.fn()}
      onOpenItemContextMenu={vi.fn()}
      onArchiveItem={vi.fn()}
    />,
  )

  it('keeps "Show more" steady during background refetches', () => {
    mocks.isFetching = true
    renderPaginatedProject()

    expect(screen.getByRole('button', { name: 'Show more' })).toBeEnabled()
    expect(screen.queryByText('Loading…')).not.toBeInTheDocument()
    expect(mocks.sessionOptions.every((options) => options.keepPreviousData === true)).toBe(true)
    expect(mocks.taskOptions.every((options) => options.keepPreviousData === true)).toBe(true)
  })

  it('shows loading only while a larger page replaces the previous one', () => {
    mocks.isFetching = true
    mocks.isPlaceholderData = true
    renderPaginatedProject()

    expect(screen.getByRole('button', { name: 'Loading…' })).toBeDisabled()
  })

  it('shows less after expansion and restores the initial item count', () => {
    render(
      <ProjectChatGroup
        orgId="org-test"
        project={{ id: 'project-test', name: 'Project Test' }}
        collapsed={false}
        query=""
        activeItemId=""
        relativeTimeNow={Date.UTC(2026, 7, 6, 12, 0)}
        enabled
        participantIds={[]}
        organizationMembers={[]}
        archivingItemId={null}
        onToggle={vi.fn()}
        onOpenItem={vi.fn()}
        onOpenItemContextMenu={vi.fn()}
        onArchiveItem={vi.fn()}
      />,
    )

    expect(screen.getByText('Session 6')).toBeInTheDocument()
    expect(screen.queryByText('Session 7')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Show less' })).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Show more' }))

    expect(screen.getByText('Session 7')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Show less' })).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Show less' }))

    expect(screen.getByText('Session 6')).toBeInTheDocument()
    expect(screen.queryByText('Session 7')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Show less' })).not.toBeInTheDocument()
  })

  it('explains the neutral status when the sandbox and agent are offline', async () => {
    const onOpenItem = vi.fn()
    mocks.tasks = [{
      id: 'offline-task',
      project_id: 'project-test',
      name: 'Offline task',
      status: TypesSpecTaskStatus.TaskStatusDone,
      sandbox_state: 'absent',
      repo_pull_requests: [{
        pr_state: 'open',
        pr_url: 'https://github.com/helixml/helix/pull/1',
      }],
    }]

    render(
      <ProjectChatGroup
        orgId="org-test"
        project={{ id: 'project-test', name: 'Project Test' }}
        collapsed={false}
        query=""
        activeItemId=""
        relativeTimeNow={Date.UTC(2026, 7, 6, 12, 0)}
        enabled
        participantIds={[]}
        organizationMembers={[]}
        archivingItemId={null}
        onToggle={vi.fn()}
        onOpenItem={onOpenItem}
        onOpenItemContextMenu={vi.fn()}
        onArchiveItem={vi.fn()}
      />,
    )

    const pullRequestLink = screen.getByRole('link', { name: 'Pull request is open' })
    expect(pullRequestLink).toHaveAttribute('href', 'https://github.com/helixml/helix/pull/1')
    expect(pullRequestLink).toHaveAttribute('target', '_blank')
    expect(pullRequestLink).toHaveStyle({ color: '#10b981' })

    fireEvent.click(pullRequestLink)
    expect(onOpenItem).not.toHaveBeenCalled()

    fireEvent.mouseOver(pullRequestLink)
    expect(await screen.findByRole('tooltip')).toHaveTextContent('Pull request is open')
    fireEvent.mouseLeave(pullRequestLink)

    expect(screen.getByText('Done')).toBeInTheDocument()
    fireEvent.mouseOver(screen.getByRole('status', { name: 'Offline' }))
    expect((await screen.findByText('Offline')).closest('[role="tooltip"]')).not.toBeNull()
  })
})
