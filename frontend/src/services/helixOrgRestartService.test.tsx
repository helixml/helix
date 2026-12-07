import type { ReactNode } from 'react'
import { act, renderHook } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import { useRestartBotAgent } from './helixOrgService'

const mocks = vi.hoisted(() => ({
  runtimeRestart: vi.fn(),
  sendMessage: vi.fn(),
  success: vi.fn(),
  warning: vi.fn(),
}))

vi.mock('../hooks/useApi', () => ({
  default: () => ({
    getApiClient: () => ({
      v1OrgsBotsRuntimeRestartCreate: mocks.runtimeRestart,
      v1SessionsMessagesCreate: mocks.sendMessage,
    }),
  }),
}))

vi.mock('../hooks/useRouter', () => ({
  default: () => ({ params: { org_id: 'org-one' } }),
}))

vi.mock('../hooks/useSnackbar', () => ({
  default: () => ({
    success: mocks.success,
    warning: mocks.warning,
  }),
}))

const createWrapper = () => {
  const queryClient = new QueryClient()
  return ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
  )
}

describe('useRestartBotAgent progress check-in', () => {
  beforeEach(() => {
    mocks.runtimeRestart.mockReset()
    mocks.sendMessage.mockReset().mockResolvedValue({ data: {} })
    mocks.success.mockReset()
    mocks.warning.mockReset()
  })

  it('reports the summary request after restarting an existing session', async () => {
    mocks.runtimeRestart.mockResolvedValue({
      data: { mode: 'runtime', session_id: 'session-one' },
    })
    const { result } = renderHook(() => useRestartBotAgent(), { wrapper: createWrapper() })

    await act(() => result.current.mutateAsync('bot-one'))

    expect(mocks.sendMessage).toHaveBeenCalledWith('session-one', expect.any(Object))
    expect(mocks.success).toHaveBeenCalledWith('Bot restarted. Progress summary requested.')
    expect(mocks.warning).not.toHaveBeenCalled()
  })

  it('keeps restart success explicit when the summary request fails', async () => {
    mocks.runtimeRestart.mockResolvedValue({
      data: { mode: 'runtime', session_id: 'session-one' },
    })
    mocks.sendMessage.mockRejectedValue(new Error('queue unavailable'))
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {})
    const { result } = renderHook(() => useRestartBotAgent(), { wrapper: createWrapper() })

    await act(() => result.current.mutateAsync('bot-one'))

    expect(mocks.warning).toHaveBeenCalledWith(
      'Bot restarted, but the progress summary could not be requested. Send a message to continue.',
    )
    expect(mocks.success).not.toHaveBeenCalled()
    consoleError.mockRestore()
  })

  it('does not request a restart summary for a first start', async () => {
    mocks.runtimeRestart.mockResolvedValue({
      data: { mode: 'first_start', session_id: 'session-one' },
    })
    const { result } = renderHook(() => useRestartBotAgent(), { wrapper: createWrapper() })

    await act(() => result.current.mutateAsync('bot-one'))

    expect(mocks.sendMessage).not.toHaveBeenCalled()
    expect(mocks.success).toHaveBeenCalledWith('Bot started.')
    expect(mocks.warning).not.toHaveBeenCalled()
  })
})
