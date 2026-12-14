import { act, renderHook } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const state = vi.hoisted(() => ({
  account: {
    serverConfig: { edition: 'enterprise', deployment_id: 'unknown' },
    license: undefined as { valid: boolean } | undefined,
    user: { id: 'user-1' } as { id: string } | undefined,
  },
}))

vi.mock('./useAccount', () => ({ default: () => state.account }))

import useLicenseGate from './useLicenseGate'

describe('useLicenseGate', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    state.account = {
      serverConfig: { edition: 'enterprise', deployment_id: 'unknown' },
      license: undefined,
      user: { id: 'user-1' },
    }
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('expires the grace period for an authenticated user', () => {
    const { result } = renderHook(() => useLicenseGate())

    expect(result.current).toEqual({ required: true, gracePeriodExpired: false })

    act(() => vi.advanceTimersByTime(5000))

    expect(result.current).toEqual({ required: true, gracePeriodExpired: true })
  })

  it('does not expire the grace period before sign in', () => {
    state.account.user = undefined
    const { result } = renderHook(() => useLicenseGate())

    act(() => vi.advanceTimersByTime(5000))

    expect(result.current).toEqual({ required: true, gracePeriodExpired: false })
  })

  it('exempts the mac desktop edition', () => {
    state.account.serverConfig = { edition: 'mac-desktop', deployment_id: 'unknown' }
    state.account.license = { valid: false }

    const { result } = renderHook(() => useLicenseGate())

    expect(result.current).toEqual({ required: false, gracePeriodExpired: false })
  })

  it('does not require a valid license on a known deployment', () => {
    state.account.serverConfig.deployment_id = 'deployment-1'
    state.account.license = { valid: true }

    const { result } = renderHook(() => useLicenseGate())

    expect(result.current).toEqual({ required: false, gracePeriodExpired: false })
  })

  it('requires an invalid license on a known deployment', () => {
    state.account.serverConfig.deployment_id = 'deployment-1'
    state.account.license = { valid: false }

    const { result } = renderHook(() => useLicenseGate())

    expect(result.current).toEqual({ required: true, gracePeriodExpired: false })
  })

  it('starts a full new grace period after a recovered license lapses again', () => {
    state.account.serverConfig.deployment_id = 'deployment-1'
    state.account.license = { valid: false }
    const { result, rerender } = renderHook(() => useLicenseGate())

    act(() => vi.advanceTimersByTime(5000))
    expect(result.current.gracePeriodExpired).toBe(true)

    state.account.license = { valid: true }
    rerender()
    expect(result.current).toEqual({ required: false, gracePeriodExpired: false })

    state.account.license = { valid: false }
    rerender()
    act(() => vi.advanceTimersByTime(4999))
    expect(result.current).toEqual({ required: true, gracePeriodExpired: false })

    act(() => vi.advanceTimersByTime(1))
    expect(result.current).toEqual({ required: true, gracePeriodExpired: true })
  })

  it('cleans up the grace period timer on unmount', () => {
    const clearTimeoutSpy = vi.spyOn(globalThis, 'clearTimeout')
    const { unmount } = renderHook(() => useLicenseGate())

    unmount()

    expect(clearTimeoutSpy).toHaveBeenCalled()
    clearTimeoutSpy.mockRestore()
  })
})
