import type { ReactNode } from 'react'
import { describe, expect, it, vi } from 'vitest'

const mocks = vi.hoisted(() => ({
  render: vi.fn(),
}))

vi.mock('react-dom/client', () => ({
  createRoot: () => ({ render: mocks.render }),
}))

vi.mock('./App', () => ({ default: () => null }))

vi.mock('./components/system/ErrorBoundary', () => ({
  default: ({ children }: { children: ReactNode }) => children,
}))

describe('application bootstrap', () => {
  it('installs working chunk recovery before rendering the application', async () => {
    document.body.innerHTML = '<div id="root"></div><div id="error-overlay"></div>'
    sessionStorage.clear()
    const reload = vi.spyOn(window.location, 'reload').mockImplementation(() => {})
    const addEventListener = vi.spyOn(window, 'addEventListener')

    await import('./index')

    const listener = addEventListener.mock.calls.find(([type]) => type === 'vite:preloadError')?.[1]
    expect(listener).toBeTypeOf('function')
    const failure = new Event('vite:preloadError', { cancelable: true })
    Object.defineProperty(failure, 'payload', {
      value: new Error('Failed to fetch /assets/bootstrap-old.js'),
    })
    window.dispatchEvent(failure)

    expect(failure.defaultPrevented).toBe(true)
    expect(reload).toHaveBeenCalledOnce()
    expect(mocks.render).toHaveBeenCalledOnce()

    window.removeEventListener('vite:preloadError', listener as EventListener)
    addEventListener.mockRestore()
    reload.mockRestore()
  })
})
