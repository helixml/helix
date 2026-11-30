import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, renderHook } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import { useRegenerateUserAPIKey } from './userService'

const mocks = vi.hoisted(() => ({
  create: vi.fn(),
  delete: vi.fn(),
}))

vi.mock('../hooks/useApi', () => ({
  default: () => ({
    getApiClient: () => ({
      v1ApiKeysCreate: mocks.create,
      v1ApiKeysDelete: mocks.delete,
    }),
  }),
}))

describe('useRegenerateUserAPIKey', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mocks.delete.mockResolvedValue({ data: '' })
    mocks.create.mockResolvedValue({ data: 'hl-new-key' })
  })

  const renderRegenerate = () => {
    const queryClient = new QueryClient({
      defaultOptions: { mutations: { retry: false } },
    })
    const wrapper = ({ children }: { children: React.ReactNode }) => (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    )
    return renderHook(() => useRegenerateUserAPIKey(), { wrapper })
  }

  it('creates the replacement before deleting the visible key', async () => {
    const { result } = renderRegenerate()

    await act(async () => {
      await result.current.mutateAsync('hl-old-key')
    })

    expect(mocks.create).toHaveBeenCalledWith({
      name: 'API Key',
      type: 'api',
      app_id: '',
    })
    expect(mocks.delete).toHaveBeenCalledWith({ key: 'hl-old-key' })
    expect(mocks.create.mock.invocationCallOrder[0]).toBeLessThan(
      mocks.delete.mock.invocationCallOrder[0],
    )
  })

  it('keeps the visible key when creating the replacement fails', async () => {
    mocks.create.mockRejectedValue(new Error('create failed'))
    const { result } = renderRegenerate()

    await act(async () => {
      await expect(result.current.mutateAsync('hl-old-key')).rejects.toThrow('create failed')
    })

    expect(mocks.delete).not.toHaveBeenCalled()
  })
})
