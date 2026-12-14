import { act, render } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const queryCalls = vi.hoisted(() => new Map<string, boolean | undefined>())

vi.mock('../../services/appService', () => ({
  useListAppTriggerExecutions: (taskId: string, options?: { enabled?: boolean }) => {
    queryCalls.set(taskId, options?.enabled)
    return { data: undefined, isLoading: false }
  },
}))

import TasksTableExecutionsChart from './TasksTableExecutionsChart'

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

describe('TasksTableExecutionsChart', () => {
  beforeEach(() => {
    queryCalls.clear()
    observed.clear()
    globalThis.IntersectionObserver = StubIntersectionObserver
  })

  it('only enables execution polling for visible task charts', () => {
    const rendered = render(
      <>
        <TasksTableExecutionsChart taskId="task-1" />
        <TasksTableExecutionsChart taskId="task-2" />
        <TasksTableExecutionsChart taskId="task-3" />
      </>,
    )

    expect(observed.size).toBe(3)
    expect(queryCalls).toEqual(new Map([
      ['task-1', false],
      ['task-2', false],
      ['task-3', false],
    ]))

    const first = rendered.container.querySelector('[data-task-id="task-1"]')!
    act(() => setVisible(first, true))

    expect(queryCalls.get('task-1')).toBe(true)
    expect(queryCalls.get('task-2')).toBe(false)
    expect(queryCalls.get('task-3')).toBe(false)

    act(() => setVisible(first, false))
    expect(queryCalls.get('task-1')).toBe(false)
  })
})
