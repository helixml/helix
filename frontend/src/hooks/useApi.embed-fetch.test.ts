import { afterEach, describe, expect, it, vi } from 'vitest'

describe('embed fetch authentication', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
    window.history.replaceState({}, '', '/')
    vi.resetModules()
  })

  it('adds the embed bearer token to same-origin fetch requests', async () => {
    window.history.replaceState({}, '', '/embed/session/ses_1?access_token=embed-secret')
    const originalFetch = vi.fn().mockResolvedValue(new Response())
    vi.stubGlobal('fetch', originalFetch)

    await import('./useApi')
    await fetch('/api/v1/external-agents/ses_1/screenshot')

    expect(originalFetch).toHaveBeenCalledWith(
      '/api/v1/external-agents/ses_1/screenshot',
      expect.objectContaining({
        credentials: 'omit',
        headers: expect.any(Headers),
      }),
    )
    const init = originalFetch.mock.calls[0][1] as RequestInit
    expect(new Headers(init.headers).get('Authorization')).toBe('Bearer embed-secret')
  })
})
