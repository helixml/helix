import React, { type PropsWithChildren } from 'react'
import { act, renderHook } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { describe, expect, it, vi } from 'vitest'

import { invalidateSpecTaskStatusQueries, useArchiveSpecTask } from './specTaskService'

const mocks = vi.hoisted(() => ({
  archive: vi.fn(),
}))

vi.mock('../hooks/useApi', () => ({
  default: () => ({
    getApiClient: () => ({
      v1SpecTasksArchivePartialUpdate: mocks.archive,
    }),
  }),
}))

describe('invalidateSpecTaskStatusQueries', () => {
  it('invalidates the active task and all task lists without touching unrelated queries', async () => {
    const queryClient = new QueryClient()
    const taskKey = ['spec-tasks', 'task-one'] as const
    const firstListKey = ['spec-tasks', 'list', { projectId: 'project-one' }] as const
    const secondListKey = ['spec-tasks', 'list', { projectId: 'project-two' }] as const
    const unrelatedKey = ['sessions', 'project-one'] as const

    queryClient.setQueryData(taskKey, { id: 'task-one' })
    queryClient.setQueryData(firstListKey, [{ id: 'task-one' }])
    queryClient.setQueryData(secondListKey, [{ id: 'task-two' }])
    queryClient.setQueryData(unrelatedKey, [])

    await invalidateSpecTaskStatusQueries(queryClient, 'task-one')

    expect(queryClient.getQueryState(taskKey)?.isInvalidated).toBe(true)
    expect(queryClient.getQueryState(firstListKey)?.isInvalidated).toBe(true)
    expect(queryClient.getQueryState(secondListKey)?.isInvalidated).toBe(true)
    expect(queryClient.getQueryState(unrelatedKey)?.isInvalidated).toBe(false)
  })
})

describe('useArchiveSpecTask', () => {
  it('invalidates the task family and projects once after archiving', async () => {
    mocks.archive.mockResolvedValue({ data: { id: 'task-one', archived: true } })
    const queryClient = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    })
    const invalidateQueries = vi
      .spyOn(queryClient, 'invalidateQueries')
      .mockResolvedValue()
    const wrapper = ({ children }: PropsWithChildren) =>
      React.createElement(QueryClientProvider, { client: queryClient }, children)
    const { result } = renderHook(() => useArchiveSpecTask(), { wrapper })

    await act(() => result.current.mutateAsync({
      taskId: 'task-one',
      archived: true,
    }))

    expect(invalidateQueries.mock.calls).toEqual([
      [{ queryKey: ['spec-tasks'] }],
      [{ queryKey: ['projects'] }],
    ])
  })
})
