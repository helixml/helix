import { afterEach, describe, expect, it, vi } from 'vitest'

describe('embed fetch authentication', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
    window.sessionStorage.clear()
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
    expect(window.location.search).toBe('')
  })

  it('retains the embed bearer token across reloads of the same embed path after URL stripping', async () => {
    window.history.replaceState({}, '', '/embed/task/spt_1?access_token=embed-secret-1')
    const originalFetch = vi.fn().mockResolvedValue(new Response())
    vi.stubGlobal('fetch', originalFetch)

    const first = await import('./useApi')
    expect(first.getEmbedAccessToken()).toBe('embed-secret-1')
    expect(window.location.pathname).toBe('/embed/task/spt_1')
    expect(window.location.search).toBe('')

    // Simulate iframe reload (window.location.reload() after replaceState stripped ?access_token)
    vi.resetModules()
    const reloadedFetch = vi.fn().mockResolvedValue(new Response())
    vi.stubGlobal('fetch', reloadedFetch)

    const second = await import('./useApi')
    expect(second.getEmbedAccessToken()).toBe('embed-secret-1')
    await fetch('/api/v1/spec-tasks/spt_1')
    const init = reloadedFetch.mock.calls[0][1] as RequestInit
    expect(new Headers(init.headers).get('Authorization')).toBe('Bearer embed-secret-1')
  })

  it('does not leak an embed token to another embed path or a non-embed route', async () => {
    window.history.replaceState({}, '', '/embed/task/spt_1?access_token=embed-secret-1')
    await import('./useApi')

    vi.resetModules()
    window.history.replaceState({}, '', '/embed/task/spt_2')
    const otherTask = await import('./useApi')
    expect(otherTask.getEmbedAccessToken()).toBeNull()

    vi.resetModules()
    window.history.replaceState({}, '', '/orgs/org_1')
    const nonEmbed = await import('./useApi')
    expect(nonEmbed.getEmbedAccessToken()).toBeNull()
  })

  it('overwrites a cached embed token when a fresh access_token arrives in the URL', async () => {
    window.history.replaceState({}, '', '/embed/task/spt_1?access_token=old-token')
    await import('./useApi')

    vi.resetModules()
    window.history.replaceState({}, '', '/embed/task/spt_1?access_token=new-token')
    const refreshed = await import('./useApi')
    expect(refreshed.getEmbedAccessToken()).toBe('new-token')

    vi.resetModules()
    const afterReload = await import('./useApi')
    expect(afterReload.getEmbedAccessToken()).toBe('new-token')
  })

  it('still works when sessionStorage throws SecurityError', async () => {
    const spy = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new DOMException('Blocked', 'SecurityError')
    })
    try {
      window.history.replaceState({}, '', '/embed/task/spt_1?access_token=fallback-tok')
      const mod = await import('./useApi')
      expect(mod.getEmbedAccessToken()).toBe('fallback-tok')
      expect(window.location.search).toBe('')
    } finally {
      spy.mockRestore()
    }
  })
})
