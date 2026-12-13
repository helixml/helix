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
})
