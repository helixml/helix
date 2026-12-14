import { describe, expect, it } from 'vitest'

import router, { getApplicationRoute } from './router'

describe('route shell metadata', () => {
  it.each([
    ['/login', 'login'],
    ['/password-reset', 'password-reset'],
    ['/password-reset-complete?token=reset-token', 'password-reset-complete'],
  ])('routes %s through the auth shell', (path, name) => {
    const matched = router.matchPath(path)

    expect(matched?.name).toBe(name)
    expect(getApplicationRoute(matched?.name).meta.auth).toBe(true)
  })

  it('keeps the public artifact viewer in the application shell', () => {
    const matched = router.matchPath('/artifacts/artifact-1')

    expect(matched?.name).toBe('artifact_viewer')
    expect(getApplicationRoute(matched?.name).meta.auth).not.toBe(true)
  })

  it('keeps application routes in the application shell', () => {
    const matched = router.matchPath('/orgs/acme')

    expect(matched?.name).toBe('org_projects')
    expect(getApplicationRoute(matched?.name).meta.auth).not.toBe(true)
  })
})
