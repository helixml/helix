import { describe, expect, it, vi } from 'vitest'
import {
  RESTART_CHECK_IN_PROMPT,
  queueRestartCheckIn,
  restartSessionWithCheckIn,
} from './restartCheckInService'

function client() {
  return {
    v1SessionsRestartAgentCreate: vi.fn().mockResolvedValue({ data: {} }),
    v1SessionsMessagesCreate: vi.fn().mockResolvedValue({ data: {} }),
  }
}

describe('restart check-in', () => {
  it('restarts before queuing a summary request without interrupting work', async () => {
    const api = client()

    const result = await restartSessionWithCheckIn(api, 'session-1')

    expect(result).toEqual({ status: 'queued' })
    expect(api.v1SessionsRestartAgentCreate).toHaveBeenCalledWith('session-1')
    expect(api.v1SessionsMessagesCreate).toHaveBeenCalledWith('session-1', {
      content: RESTART_CHECK_IN_PROMPT,
    })
    expect(api.v1SessionsRestartAgentCreate.mock.invocationCallOrder[0]).toBeLessThan(
      api.v1SessionsMessagesCreate.mock.invocationCallOrder[0],
    )
    expect(RESTART_CHECK_IN_PROMPT).toContain('wait for the human user to reply "Continue"')
  })

  it('does not queue a summary when restarting fails', async () => {
    const api = client()
    api.v1SessionsRestartAgentCreate.mockRejectedValue(new Error('restart failed'))

    await expect(restartSessionWithCheckIn(api, 'session-1')).rejects.toThrow(
      'restart failed',
    )
    expect(api.v1SessionsMessagesCreate).not.toHaveBeenCalled()
  })

  it('reports summary failure separately after a successful restart', async () => {
    const api = client()
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {})
    api.v1SessionsMessagesCreate.mockRejectedValue(new Error('queue failed'))

    const result = await restartSessionWithCheckIn(api, 'session-1')

    expect(result.status).toBe('failed')
    expect(api.v1SessionsRestartAgentCreate).toHaveBeenCalledOnce()
    expect(consoleError).toHaveBeenCalledWith(
      'Runtime restarted, but the progress summary could not be queued:',
      expect.any(Error),
    )
    consoleError.mockRestore()
  })

  it('queues a summary for an existing bot runtime session', async () => {
    const api = client()

    await expect(queueRestartCheckIn(api, 'session-2')).resolves.toEqual({ status: 'queued' })
    expect(api.v1SessionsMessagesCreate).toHaveBeenCalledWith('session-2', {
      content: RESTART_CHECK_IN_PROMPT,
    })
  })
})
