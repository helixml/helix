import { beforeEach, describe, expect, it, vi } from 'vitest'

import { createChunkLoadRecoveryHandler, installChunkLoadRecovery } from './chunkLoadRecovery'

function preloadError(message: string) {
  const event = new Event('vite:preloadError', { cancelable: true })
  Object.defineProperty(event, 'payload', { value: new Error(message) })
  return event
}

describe('chunk load recovery', () => {
  beforeEach(() => {
    sessionStorage.clear()
  })

  it('reloads once for a failed deployed chunk', () => {
    const reload = vi.fn()
    const markReloadPending = vi.fn()
    const handler = createChunkLoadRecoveryHandler(sessionStorage, reload, markReloadPending)
    const firstFailure = preloadError('Failed to fetch /assets/AppShell-old.js')
    const repeatedFailure = preloadError('Failed to fetch /assets/AppShell-old.js')

    handler(firstFailure)
    handler(repeatedFailure)

    expect(firstFailure.defaultPrevented).toBe(true)
    expect(repeatedFailure.defaultPrevented).toBe(false)
    expect(markReloadPending).toHaveBeenCalledTimes(1)
    expect(reload).toHaveBeenCalledTimes(1)
  })

  it('does not reload the same failed chunk after a fresh bootstrap', () => {
    const reload = vi.fn()
    const firstHandler = createChunkLoadRecoveryHandler(sessionStorage, reload)
    firstHandler(preloadError('Failed to fetch /assets/AppShell-old.js'))

    const nextHandler = createChunkLoadRecoveryHandler(sessionStorage, reload)
    const repeatedFailure = preloadError('Failed to fetch /assets/AppShell-old.js')
    nextHandler(repeatedFailure)

    expect(repeatedFailure.defaultPrevented).toBe(false)
    expect(reload).toHaveBeenCalledTimes(1)
  })

  it('does not loop when different missing chunks fail across bootstraps', () => {
    const reload = vi.fn()
    createChunkLoadRecoveryHandler(sessionStorage, reload)(
      preloadError('Failed to fetch /assets/A-old.js'),
    )
    createChunkLoadRecoveryHandler(sessionStorage, reload)(
      preloadError('Failed to fetch /assets/B-old.js'),
    )
    const repeatedFailure = preloadError('Failed to fetch /assets/A-old.js')
    createChunkLoadRecoveryHandler(sessionStorage, reload)(repeatedFailure)

    expect(repeatedFailure.defaultPrevented).toBe(false)
    expect(reload).toHaveBeenCalledTimes(2)
  })

  it('can recover a later deployment with a different chunk hash', () => {
    const reload = vi.fn()
    const firstHandler = createChunkLoadRecoveryHandler(sessionStorage, reload)
    firstHandler(preloadError('Failed to fetch /assets/AppShell-old.js'))

    const nextHandler = createChunkLoadRecoveryHandler(sessionStorage, reload)
    const laterFailure = preloadError('Failed to fetch /assets/AppShell-new.js')
    nextHandler(laterFailure)

    expect(laterFailure.defaultPrevented).toBe(true)
    expect(reload).toHaveBeenCalledTimes(2)
  })

  it('preserves the error when session storage is unavailable', () => {
    const reload = vi.fn()
    const storage = {
      getItem: () => {
        throw new Error('storage blocked')
      },
    } as unknown as Storage
    const handler = createChunkLoadRecoveryHandler(storage, reload)
    const failure = preloadError('Failed to fetch /assets/AppShell-old.js')

    handler(failure)

    expect(failure.defaultPrevented).toBe(false)
    expect(reload).not.toHaveBeenCalled()
  })

  it('preserves the error when writing session storage fails', () => {
    const reload = vi.fn()
    const storage = {
      getItem: () => null,
      setItem: () => {
        throw new Error('storage full')
      },
    } as unknown as Storage
    const handler = createChunkLoadRecoveryHandler(storage, reload)
    const failure = preloadError('Failed to fetch /assets/AppShell-old.js')

    handler(failure)

    expect(failure.defaultPrevented).toBe(false)
    expect(reload).not.toHaveBeenCalled()
  })

  it('does not intercept ordinary errors', () => {
    const reload = vi.fn()
    const handler = createChunkLoadRecoveryHandler(sessionStorage, reload)
    const error = new Event('error', { cancelable: true })
    Object.defineProperty(error, 'payload', {
      value: new Error('Application failed'),
    })

    handler(error)

    expect(error.defaultPrevented).toBe(false)
    expect(reload).not.toHaveBeenCalled()
  })

  it('installs the window preload error listener', () => {
    const reload = vi.spyOn(window.location, 'reload').mockImplementation(() => {})
    const addEventListener = vi.spyOn(window, 'addEventListener')
    installChunkLoadRecovery()
    const listener = addEventListener.mock.calls.find(([type]) => type === 'vite:preloadError')?.[1]
    const firstFailure = preloadError('Failed to fetch /assets/installed-old.js')
    const repeatedFailure = preloadError('Failed to fetch /assets/installed-old.js')

    window.dispatchEvent(firstFailure)
    window.dispatchEvent(repeatedFailure)

    expect(firstFailure.defaultPrevented).toBe(true)
    expect(repeatedFailure.defaultPrevented).toBe(false)
    expect(reload).toHaveBeenCalledTimes(1)
    window.removeEventListener('vite:preloadError', listener as EventListener)
    addEventListener.mockRestore()
    reload.mockRestore()
  })
})
