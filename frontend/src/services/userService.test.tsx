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
  let invalidate: ReturnType<typeof vi.spyOn>
  beforeEach(() => {
    vi.clearAllMocks()
    mocks.delete.mockResolvedValue({ data: '' })
    mocks.create.mockResolvedValue({ data: 'hl-new-key' })
  })

  const renderRegenerate = () => {
    const queryClient = new QueryClient({
      defaultOptions: { mutations: { retry: false } },
    })
    invalidate = vi.spyOn(queryClient, 'invalidateQueries')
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

  it('removes the new key and refreshes the list when deleting the old key fails', async () => {
    mocks.delete.mockImplementation(({ key }: { key: string }) =>
      key === 'hl-old-key' ? Promise.reject(new Error('delete failed')) : Promise.resolve({ data: '' }),
    )
    const { result } = renderRegenerate()

    await act(async () => {
      await expect(result.current.mutateAsync('hl-old-key')).rejects.toThrow('delete failed')
    })

    expect(mocks.delete.mock.calls).toEqual([[{ key: 'hl-old-key' }], [{ key: 'hl-new-key' }]])
    expect(invalidate).toHaveBeenCalled()
  })

  it('says both keys are active when the rollback also fails', async () => {
    mocks.delete.mockImplementation(({ key }: { key: string }) =>
      Promise.reject(new Error(key === 'hl-old-key' ? 'delete failed' : 'rollback failed')),
    )
    const { result } = renderRegenerate()

    await act(async () => {
      await expect(result.current.mutateAsync('hl-old-key')).rejects.toThrow(
        'delete failed; the new key could not be removed either (rollback failed), so both keys are still active',
      )
    })

    expect(invalidate).toHaveBeenCalled()
  })
})
