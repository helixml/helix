import { describe, expect, it } from 'vitest'

import { projectsListQueryKey, sidebarProjectsQueryKey } from './projectService'

describe('sidebarProjectsQueryKey', () => {
  it('shares the per-org invalidation prefix and separates users and filters', () => {
    const key = sidebarProjectsQueryKey('user-one', 'org-one', 'owner-one', false)

    expect(key.slice(0, 2)).toEqual(projectsListQueryKey('org-one'))
    expect(sidebarProjectsQueryKey('user-two', 'org-one', 'owner-one', false)).not.toEqual(key)
    expect(sidebarProjectsQueryKey('user-one', 'org-one', 'owner-one', true)).not.toEqual(key)
  })
})
