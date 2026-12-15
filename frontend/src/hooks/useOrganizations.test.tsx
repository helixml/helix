import { beforeEach, describe, expect, it, vi } from 'vitest'
import { act, renderHook, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { ReactNode } from 'react'

// vi.mock is hoisted above imports, so mock state lives in mutable objects.
const mockRouterState = { name: 'org_chat', params: {} as Record<string, string> }
const mockNavigate = vi.fn()
const mockSnackbarError = vi.fn()

const mockV1OrganizationsList = vi.fn()
const mockV1OrganizationsDetail = vi.fn()
const mockV1OrganizationsMembersDetail = vi.fn()
const mockV1OrganizationsRolesDetail = vi.fn()
const mockV1OrganizationsTeamsDetail = vi.fn()
const mockV1OrganizationsTeamsMembersDetail = vi.fn()
const mockV1OrganizationsMembersUpdate = vi.fn()

const stableClient = {
  v1OrganizationsList: mockV1OrganizationsList,
  v1OrganizationsDetail: mockV1OrganizationsDetail,
  v1OrganizationsMembersDetail: mockV1OrganizationsMembersDetail,
  v1OrganizationsRolesDetail: mockV1OrganizationsRolesDetail,
  v1OrganizationsTeamsDetail: mockV1OrganizationsTeamsDetail,
  v1OrganizationsTeamsMembersDetail: mockV1OrganizationsTeamsMembersDetail,
  v1OrganizationsMembersUpdate: mockV1OrganizationsMembersUpdate,
}

vi.mock('./useApi', () => ({
  default: () => ({ getApiClient: () => stableClient }),
}))

vi.mock('./useSnackbar', () => ({
  default: () => ({
    error: mockSnackbarError,
    success: vi.fn(),
    info: vi.fn(),
  }),
}))

vi.mock('./useRouter', () => ({
  default: () => ({
    name: mockRouterState.name,
    params: mockRouterState.params,
    meta: {},
    navigate: mockNavigate,
    navigateReplace: vi.fn(),
    setParams: vi.fn(),
    mergeParams: vi.fn(),
    replaceParams: vi.fn(),
    removeParams: vi.fn(),
  }),
}))

import useOrganizations from './useOrganizations'
import { SELECTED_ORG_STORAGE_KEY } from '../utils/localStorage'

const httpError = (status: number) =>
  Object.assign(new Error(`Request failed with status code ${status}`), {
    response: { status },
  })

const deferred = <T,>() => {
  let resolve!: (value: T) => void
  let reject!: (error: unknown) => void
  const promise = new Promise<T>((next, fail) => {
    resolve = next
    reject = fail
  })
  return { promise, resolve, reject }
}

/** The signed-in user is a member of exactly one org. */
const MY_ORG = { id: 'org_mine', name: 'mr-tester-org1', member: true, viewer_role: 'owner' }
const USER = 'usr_tester'

function setupOrgList(orgs: any[] = [MY_ORG]) {
  mockV1OrganizationsList.mockResolvedValue({ data: orgs })
}

let queryClient: QueryClient

function wrapper({ children }: { children: ReactNode }) {
  return <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
}

/** Render the hook for a signed-in user and wait for the list to settle. */
async function renderInitialized(userId = USER) {
  const rendered = renderHook(
    ({ user }: { user: string }) => useOrganizations(user),
    { wrapper, initialProps: { user: userId } },
  )
  await waitFor(() => expect(rendered.result.current.initialized).toBe(true))
  return rendered
}

function expectNoRosterReads() {
  expect(mockV1OrganizationsMembersDetail).not.toHaveBeenCalled()
  expect(mockV1OrganizationsRolesDetail).not.toHaveBeenCalled()
  expect(mockV1OrganizationsTeamsDetail).not.toHaveBeenCalled()
  expect(mockV1OrganizationsTeamsMembersDetail).not.toHaveBeenCalled()
}

beforeEach(() => {
  vi.clearAllMocks()
  mockV1OrganizationsList.mockReset()
  mockV1OrganizationsDetail.mockReset()
  localStorage.clear()
  mockRouterState.name = 'org_chat'
  mockRouterState.params = {}
  queryClient = new QueryClient({ defaultOptions: { queries: { gcTime: Infinity } } })
  setupOrgList()
  mockV1OrganizationsDetail.mockResolvedValue({ data: MY_ORG })
})

describe('useOrganizations list', () => {
  it('publishes the list without reading any org roster', async () => {
    setupOrgList([
      MY_ORG,
      { id: 'org_b', name: 'b-org', member: true, viewer_role: 'member' },
      { id: 'org_c', name: 'c-org', member: true, viewer_role: 'member' },
    ])

    const { result } = await renderInitialized()

    expect(result.current.listLoaded).toBe(true)
    expect(result.current.organizations.map((org) => org.name)).toEqual(['b-org', 'c-org', 'mr-tester-org1'])
    expect(mockV1OrganizationsList).toHaveBeenCalledTimes(1)
    expectNoRosterReads()
  })

  it('does not load anything until a user is known', async () => {
    const { result } = renderHook(() => useOrganizations(''), { wrapper })

    expect(result.current.initialized).toBe(false)
    expect(result.current.listLoaded).toBe(false)
    expect(mockV1OrganizationsList).not.toHaveBeenCalled()
  })

  it('treats a genuinely empty list as loaded and empty', async () => {
    setupOrgList([])

    const { result } = await renderInitialized()

    expect(result.current.listLoaded).toBe(true)
    expect(result.current.organizations).toEqual([])
  })

  // A failed list load is "we don't know", not "you have no orgs".
  it.each([500, 0])('reports a failed list (%i) as settled but not loaded', async (status) => {
    mockV1OrganizationsList.mockRejectedValue(
      status === 0 ? new Error('Network Error') : httpError(status)
    )

    const { result } = await renderInitialized()

    expect(result.current.listLoaded).toBe(false)
    expect(result.current.organizations).toEqual([])
    expect(mockSnackbarError).toHaveBeenCalledTimes(1)
    // No retries holding the page back.
    expect(mockV1OrganizationsList).toHaveBeenCalledTimes(1)
  })

  it('reports a failed list as failed until a retry loads it', async () => {
    mockV1OrganizationsList.mockRejectedValueOnce(httpError(500))
    const { result } = await renderInitialized()
    await waitFor(() => expect(result.current.listFailed).toBe(true))

    const retry = deferred<{ data: any[] }>()
    mockV1OrganizationsList.mockReturnValueOnce(retry.promise)
    act(() => {
      result.current.loadOrganizations()
    })
    // Retrying is loading again, not failed.
    await waitFor(() => expect(result.current.listFailed).toBe(false))
    expect(result.current.listLoaded).toBe(false)

    await act(async () => {
      retry.resolve({ data: [MY_ORG] })
    })
    await waitFor(() => expect(result.current.listLoaded).toBe(true))
    expect(result.current.listFailed).toBe(false)
  })

  it('never shows the previous user\'s orgs after switching user', async () => {
    const { result, rerender } = await renderInitialized('usr_a')
    expect(result.current.organizations).toHaveLength(1)

    const nextList = deferred<{ data: any[] }>()
    mockV1OrganizationsList.mockReturnValue(nextList.promise)
    rerender({ user: 'usr_b' })

    // While user B's list is in flight, nothing of user A's is visible.
    expect(result.current.organizations).toEqual([])
    expect(result.current.listLoaded).toBe(false)
    expect(result.current.initialized).toBe(false)

    await act(async () => {
      nextList.resolve({ data: [{ id: 'org_b', name: 'b-org', member: true, viewer_role: 'member' }] })
    })
    await waitFor(() => expect(result.current.organizations.map((org) => org.id)).toEqual(['org_b']))
  })

  it('clears the list on sign-out', async () => {
    const { result, rerender } = await renderInitialized()
    expect(result.current.organizations).toHaveLength(1)

    rerender({ user: '' })

    expect(result.current.organizations).toEqual([])
    expect(result.current.listLoaded).toBe(false)
    expect(result.current.organization).toBeUndefined()
  })
})

describe('useOrganizations selected org', () => {
  it('resolves the URL org from the list while its detail is still loading', async () => {
    mockRouterState.params = { org_id: 'mr-tester-org1' }
    const detail = deferred<{ data: typeof MY_ORG }>()
    mockV1OrganizationsDetail.mockReturnValue(detail.promise)

    const { result } = await renderInitialized()

    await waitFor(() => expect(mockV1OrganizationsDetail).toHaveBeenCalledWith('org_mine'))
    // Detail still pending: the org, including the caller's role, is already usable.
    expect(result.current.organization).toMatchObject({ id: 'org_mine', viewer_role: 'owner' })
    expectNoRosterReads()

    await act(async () => {
      detail.resolve({ data: { ...MY_ORG, display_name: 'Fresh name', viewer_role: undefined } as any })
    })
    await waitFor(() => expect(result.current.organization?.display_name).toBe('Fresh name'))
    // The detail row carries no caller role; the list's is kept.
    expect(result.current.organization?.viewer_role).toBe('owner')
  })

  // A member-role change can change the caller's own role, which lives on
  // the list, so it must refresh the list as well as the roster.
  it('refreshes the list after changing a member role', async () => {
    mockRouterState.params = { org_id: 'mr-tester-org1' }
    mockV1OrganizationsMembersUpdate.mockResolvedValue({ data: {} })
    const { result } = await renderInitialized()
    expect(mockV1OrganizationsList).toHaveBeenCalledTimes(1)

    await act(async () => {
      await result.current.updateOrganizationMemberRole('org_mine', 'usr_x', 'member' as any)
    })

    expect(mockV1OrganizationsList).toHaveBeenCalledTimes(2)
  })
})

describe('useOrganizations stale org recovery', () => {
  // The reported bug: signing in as a different user on a browser that still
  // had `selected_org=unmanned-org` dropped you into an org you have no
  // membership in. The page then fired a wall of 403/500s and the org switcher
  // rendered blank, with nothing to move you off it.
  it('leaves an org the user has no access to, and forgets it', async () => {
    localStorage.setItem(SELECTED_ORG_STORAGE_KEY, 'unmanned-org')
    mockRouterState.params = { org_id: 'unmanned-org' }

    await renderInitialized()

    await waitFor(() =>
      expect(mockNavigate).toHaveBeenCalledWith('org_bot_session', { org_id: 'mr-tester-org1', bot_id: 'chief-of-staff' })
    )
    expect(localStorage.getItem(SELECTED_ORG_STORAGE_KEY)).toBe('mr-tester-org1')
    // We must never request details for an org we were told we can't see.
    expect(mockV1OrganizationsDetail).not.toHaveBeenCalled()
  })

  it('sends the user to the org picker when they have no usable org', async () => {
    localStorage.setItem(SELECTED_ORG_STORAGE_KEY, 'unmanned-org')
    mockRouterState.params = { org_id: 'unmanned-org' }
    setupOrgList([])

    await renderInitialized()

    await waitFor(() => expect(mockNavigate).toHaveBeenCalledWith('orgs'))
    expect(localStorage.getItem(SELECTED_ORG_STORAGE_KEY)).toBeNull()
  })

  it('stays put when the URL org is one of ours', async () => {
    localStorage.setItem(SELECTED_ORG_STORAGE_KEY, 'mr-tester-org1')
    mockRouterState.params = { org_id: 'mr-tester-org1' }

    await renderInitialized()

    await waitFor(() => expect(mockV1OrganizationsDetail).toHaveBeenCalledWith('org_mine'))
    expect(mockNavigate).not.toHaveBeenCalled()
    expect(localStorage.getItem(SELECTED_ORG_STORAGE_KEY)).toBe('mr-tester-org1')
  })

  // A failed list load leaves `initialized` true with an empty
  // `organizations`. That is "we don't know", not "you have no orgs" —
  // treating them the same evicts a user from an org they can fully access
  // whenever GET /organizations blips.
  it.each([500, 0])(
    'stays put when the org list request itself failed (%i)',
    async (status) => {
      localStorage.setItem(SELECTED_ORG_STORAGE_KEY, 'mr-tester-org1')
      mockRouterState.params = { org_id: 'mr-tester-org1' }
      mockV1OrganizationsList.mockRejectedValue(
        status === 0 ? new Error('Network Error') : httpError(status)
      )

      const { result } = await renderInitialized()

      expect(result.current.organizations).toEqual([])
      expect(mockNavigate).not.toHaveBeenCalled()
      expect(localStorage.getItem(SELECTED_ORG_STORAGE_KEY)).toBe('mr-tester-org1')
    }
  )

  // Once the list does load and genuinely lacks the org, the user really
  // can't use it and is moved on.
  it('recovers on the next successful load after a failed one', async () => {
    localStorage.setItem(SELECTED_ORG_STORAGE_KEY, 'unmanned-org')
    mockRouterState.params = { org_id: 'unmanned-org' }
    mockV1OrganizationsList.mockRejectedValueOnce(httpError(500))

    const { result } = await renderInitialized()
    expect(mockNavigate).not.toHaveBeenCalled()

    // Retry succeeds; only now do we know the org isn't ours.
    await act(async () => {
      await result.current.loadOrganizations()
    })
    await waitFor(() =>
      expect(mockNavigate).toHaveBeenCalledWith('org_bot_session', { org_id: 'mr-tester-org1', bot_id: 'chief-of-staff' })
    )
  })

  it('leaves an org whose membership was revoked once the list is refreshed', async () => {
    mockRouterState.params = { org_id: 'mr-tester-org1' }
    setupOrgList([MY_ORG, { id: 'org_other', name: 'other-org', member: true, viewer_role: 'member' }])
    const { result } = await renderInitialized()
    expect(mockNavigate).not.toHaveBeenCalled()

    setupOrgList([{ id: 'org_other', name: 'other-org', member: true, viewer_role: 'member' }])
    await act(async () => {
      await result.current.loadOrganizations()
    })

    await waitFor(() =>
      expect(mockNavigate).toHaveBeenCalledWith('org_bot_session', { org_id: 'other-org', bot_id: 'chief-of-staff' })
    )
  })

  it('never redirects out of an embed route', async () => {
    // Scoped embed keys see an empty org list by design.
    mockRouterState.name = 'embed_task'
    mockRouterState.params = { org_id: 'unmanned-org' }
    setupOrgList([])

    await renderInitialized()

    expect(mockNavigate).not.toHaveBeenCalled()
  })
})

describe('useOrganizations selected org detail errors', () => {
  beforeEach(() => {
    mockRouterState.params = { org_id: 'mr-tester-org1' }
    setupOrgList([MY_ORG, { id: 'org_other', name: 'other-org', member: true, viewer_role: 'member' }])
  })

  // Membership can be revoked between the list load and the detail load.
  it.each([403, 404])(
    'forgets the org, leaves once, and refreshes the list when the detail request answers %i',
    async (status) => {
      localStorage.setItem(SELECTED_ORG_STORAGE_KEY, 'mr-tester-org1')
      mockV1OrganizationsDetail.mockRejectedValue(httpError(status))

      const { result } = await renderInitialized()

      await waitFor(() => expect(mockNavigate).toHaveBeenCalled())
      expect(mockNavigate).toHaveBeenCalledTimes(1)
      expect(mockNavigate).toHaveBeenCalledWith('org_bot_session', { org_id: 'other-org', bot_id: 'chief-of-staff' })
      expect(result.current.organization).toBeUndefined()
      // Recovery lands on a different org, so the remembered slug must change.
      expect(localStorage.getItem(SELECTED_ORG_STORAGE_KEY)).toBe('other-org')
      await waitFor(() => expect(mockV1OrganizationsList).toHaveBeenCalledTimes(2))
      expectNoRosterReads()
    }
  )

  // The list refresh after a refusal can fail, leaving the org listed. Picking
  // it again must not strand the user on a page with no org and no feedback.
  it('leaves again when a re-entered org refuses again', async () => {
    mockV1OrganizationsDetail.mockImplementation(async (id: string) => {
      if (id === 'org_mine') throw httpError(403)
      return { data: { id, name: 'other-org' } }
    })
    const { rerender } = await renderInitialized()
    await waitFor(() => expect(mockNavigate).toHaveBeenCalledTimes(1))

    mockV1OrganizationsList.mockRejectedValue(httpError(500))
    mockRouterState.params = { org_id: 'other-org' }
    rerender({ user: USER })
    mockRouterState.params = { org_id: 'mr-tester-org1' }
    rerender({ user: USER })

    await waitFor(() => expect(mockNavigate).toHaveBeenCalledTimes(2))
    expect(mockNavigate).toHaveBeenLastCalledWith('org_bot_session', { org_id: 'other-org', bot_id: 'chief-of-staff' })
  })

  // A transient failure must NOT eject the user — they should be able to retry
  // or wait for auth to recover.
  it.each([401, 500])('keeps the user in place on a transient %i', async (status) => {
    localStorage.setItem(SELECTED_ORG_STORAGE_KEY, 'mr-tester-org1')
    mockV1OrganizationsDetail.mockRejectedValue(httpError(status))

    const { result } = await renderInitialized()

    await waitFor(() => expect(mockSnackbarError).toHaveBeenCalled())
    expect(mockNavigate).not.toHaveBeenCalled()
    expect(localStorage.getItem(SELECTED_ORG_STORAGE_KEY)).toBe('mr-tester-org1')
    // The list entry still serves the page.
    expect(result.current.organization?.id).toBe('org_mine')
  })
})
