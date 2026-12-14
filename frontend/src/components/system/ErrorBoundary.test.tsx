import { render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const mocks = vi.hoisted(() => ({
  chunkReloadPending: false,
  logErrorToSession: vi.fn(),
}))

vi.mock('../../utils/isMobileOrTablet', () => ({
  isMobileOrTablet: () => true,
}))

vi.mock('../../utils/chunkLoadRecovery', () => ({
  isChunkLoadRecoveryPending: () => mocks.chunkReloadPending,
}))

vi.mock('../../utils/errorSessionLog', () => ({
  logErrorToSession: mocks.logErrorToSession,
  getRecentErrors: () => [],
  clearErrorLog: vi.fn(),
}))

import ErrorBoundary from './ErrorBoundary'

function BrokenPage(): never {
  throw new Error('Page failed')
}

describe('ErrorBoundary chunk recovery logging', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mocks.chunkReloadPending = false
    vi.spyOn(console, 'error').mockImplementation(() => {})
  })

  it('does not persist the synthetic React.lazy error during a chunk reload', () => {
    mocks.chunkReloadPending = true

    render(
      <ErrorBoundary>
        <BrokenPage />
      </ErrorBoundary>,
    )

    expect(screen.getByText('Page failed')).toBeInTheDocument()
    expect(mocks.logErrorToSession).not.toHaveBeenCalled()
  })

  it('continues to persist normal application errors', () => {
    render(
      <ErrorBoundary>
        <BrokenPage />
      </ErrorBoundary>,
    )

    expect(mocks.logErrorToSession).toHaveBeenCalledWith(
      'Page failed',
      expect.any(String),
    )
  })
})
