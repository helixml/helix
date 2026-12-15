import { describe, it, expect, vi, beforeEach } from 'vitest'
import { renderHook, waitFor, act } from '@testing-library/react'
import { createElement, type ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

// Mutable state for mock factories (vi.mock is hoisted above imports)
const mockRouterState = { name: 'home', meta: {} as Record<string, any> }
const mockOrgState = {
  initialized: true,
  listLoaded: true,
  organizations: [] as any[],
  organization: undefined as any,
  userIds: [] as string[],
}

const mockNavigateReplace = vi.fn()
const mockNavigate = vi.fn()
const mockLoadOrganizations = vi.fn().mockResolvedValue(undefined)
const mockApiGet = vi.fn()
const mockV1AuthLogoutCreate = vi.fn()
const mockV1AuthAuthenticatedList = vi.fn()
const mockV1AuthUserList = vi.fn()
const {
  mockSessionExpirySetAuthProvider,
  mockSessionExpiryOnVisibilityChange,
  mockConfigState,
} = vi.hoisted(() => ({
  mockSessionExpirySetAuthProvider: vi.fn(),
  mockSessionExpiryOnVisibilityChange: vi.fn(),
  mockConfigState: {} as { auth_provider?: string },
}))

vi.mock('../hooks/useApi', () => ({
  default: () => ({
    get: mockApiGet,
    post: vi.fn(),
    getApiClient: () => ({
      v1AuthLogoutCreate: mockV1AuthLogoutCreate,
      v1AuthAuthenticatedList: mockV1AuthAuthenticatedList,
      v1AuthUserList: mockV1AuthUserList,
    }),
  }),
}))

vi.mock('../utils/sessionExpiry', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../utils/sessionExpiry')>()
  return {
    ...actual,
    sessionExpiry: {
      ...actual.sessionExpiry,
      setAuthProvider: mockSessionExpirySetAuthProvider,
      onVisibilityChange: mockSessionExpiryOnVisibilityChange,
    },
  }
})

vi.mock('../hooks/useSnackbar', () => ({
  default: () => ({
    error: vi.fn(),
    success: vi.fn(),
    info: vi.fn(),
  }),
}))

vi.mock('../hooks/useLoading', () => ({
  default: () => ({
    setLoading: vi.fn(),
  }),
}))

vi.mock('../hooks/useRouter', () => ({
  default: () => ({
    name: mockRouterState.name,
    params: {},
    meta: mockRouterState.meta,
    navigate: mockNavigate,
    navigateReplace: mockNavigateReplace,
    setParams: vi.fn(),
    mergeParams: vi.fn(),
    replaceParams: vi.fn(),
    removeParams: vi.fn(),
  }),
}))

vi.mock('../services/userService', () => ({
  useGetConfig: () => ({
    data: {
      filestore_prefix: '',
      stripe_enabled: false,
      google_analytics_frontend: '',
      tools_enabled: true,
      apps_enabled: true,
      auth_provider: mockConfigState.auth_provider,
    },
    isLoading: false,
    error: null,
  }),
}))

vi.mock('../hooks/useOrganizations', () => ({
  default: (userId: string) => {
    mockOrgState.userIds.push(userId)
    return {
    initialized: mockOrgState.initialized,
    listLoaded: mockOrgState.listLoaded,
    organizations: mockOrgState.organizations,
    orgID: '',
    organization: mockOrgState.organization,
    loadOrganizations: mockLoadOrganizations,
    createOrganization: vi.fn(),
    updateOrganization: vi.fn(),
    deleteOrganization: vi.fn(),
    addMemberToOrganization: vi.fn(),
    deleteMemberFromOrganization: vi.fn(),
    updateOrganizationMemberRole: vi.fn(),
    createTeam: vi.fn(),
    createTeamWithCreator: vi.fn(),
    updateTeam: vi.fn(),
    deleteTeam: vi.fn(),
    addTeamMember: vi.fn(),
    removeTeamMember: vi.fn(),
    searchUsers: vi.fn(),
    listAppAccessGrants: vi.fn(),
    createAppAccessGrant: vi.fn(),
    updateAppAccessGrant: vi.fn(),
    deleteAppAccessGrant: vi.fn(),
    appAccessGrants: [],
    loadingAccessGrants: false,
    }
  },
  defaultOrganizationTools: {
    organizations: [],
    initialized: false,
    listLoaded: false,
    orgID: '',
  },
}))

import { useAccountContext } from './account'
import * as orgBotStartup from '../utils/orgBotStartup'

let queryClient = new QueryClient()
const wrapper = ({ children }: { children: ReactNode }) => createElement(QueryClientProvider, { client: queryClient }, children)
const renderAccount = () => renderHook(() => useAccountContext(), { wrapper })
import { SELECTED_ORG_STORAGE_KEY } from '../utils/localStorage'

function setupAuthenticatedUser(overrides: Record<string, any> = {}) {
  mockV1AuthAuthenticatedList.mockResolvedValue({ data: { authenticated: true } })
  mockV1AuthUserList.mockResolvedValue({
    data: {
      id: 'user-1',
      name: 'Test User',
      email: 'test@example.com',
      waitlisted: false,
      onboarding_completed: false,
      ...overrides,
    },
  })
}

function setupUnauthenticated() {
  mockV1AuthAuthenticatedList.mockResolvedValue({ data: { authenticated: false } })
  mockV1AuthUserList.mockRejectedValue({ response: { status: 401 }, message: 'Not authenticated' })
}

function setupDefaultApiResponses() {
  mockApiGet.mockImplementation((url: string) => {
    if (url === '/api/v1/status') {
      return Promise.resolve({ credits: 0, admin: false, config: {} })
    }
    if (url === '/api/v1/config') {
      return Promise.resolve({
        filestore_prefix: '',
        stripe_enabled: false,
        google_analytics_frontend: '',
          tools_enabled: true,
        apps_enabled: true,
      })
    }
    return Promise.resolve(null)
  })
}

describe('useAccountContext redirect logic', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    queryClient = new QueryClient()
    mockRouterState.meta = {}
    localStorage.clear()
    mockRouterState.name = 'home'
    mockOrgState.initialized = true
    mockOrgState.listLoaded = true
    mockOrgState.organizations = []
    mockOrgState.organization = undefined
    mockOrgState.userIds = []
    setupDefaultApiResponses()
  })

  describe('redirect loop prevention', () => {
    it('fresh user with no orgs and incomplete onboarding redirects only to /onboarding, never /orgs', async () => {
      setupAuthenticatedUser({ onboarding_completed: false })

      const { result } = renderAccount()

      await waitFor(() => {
        expect(result.current.initialized).toBe(true)
      })

      expect(mockNavigateReplace).toHaveBeenCalledWith('onboarding')
      expect(mockNavigateReplace).not.toHaveBeenCalledWith('orgs')
    })

    it.each([false, true])('does not redirect the artifact viewer when onboarding_completed is %s', async (completed) => {
      setupAuthenticatedUser({ onboarding_completed: completed })
      mockRouterState.name = 'artifact_viewer'

      const { result } = renderAccount()

      await waitFor(() => {
        expect(result.current.initialized).toBe(true)
      })

      expect(mockNavigateReplace).not.toHaveBeenCalledWith('onboarding')
      expect(mockNavigateReplace).not.toHaveBeenCalledWith('orgs')
    })
  })

  describe('onboarding redirect', () => {
    it('redirects to /onboarding when onboarding not completed and no orgs', async () => {
      setupAuthenticatedUser({ onboarding_completed: false })

      const { result } = renderAccount()

      await waitFor(() => {
        expect(result.current.initialized).toBe(true)
      })

      expect(mockNavigateReplace).toHaveBeenCalledWith('onboarding')
    })

    it('does not redirect to /onboarding when already on onboarding page', async () => {
      setupAuthenticatedUser({ onboarding_completed: false })
      mockRouterState.name = 'onboarding'

      const { result } = renderAccount()

      await waitFor(() => {
        expect(result.current.initialized).toBe(true)
      })

      expect(mockNavigateReplace).not.toHaveBeenCalledWith('onboarding')
    })

    it('does not redirect to /onboarding when onboarding is completed', async () => {
      setupAuthenticatedUser({ onboarding_completed: true })

      const { result } = renderAccount()

      await waitFor(() => {
        expect(result.current.initialized).toBe(true)
      })

      expect(mockNavigateReplace).not.toHaveBeenCalledWith('onboarding')
    })

    it('does not redirect to /onboarding when user has organizations', async () => {
      setupAuthenticatedUser({ onboarding_completed: false })
      mockOrgState.organizations = [{ id: 'org-1', name: 'my-org', member: true }]

      const { result } = renderAccount()

      await waitFor(() => {
        expect(result.current.initialized).toBe(true)
      })

      expect(mockNavigateReplace).not.toHaveBeenCalledWith('onboarding')
    })

    it('does not redirect to /onboarding when user is waitlisted', async () => {
      setupAuthenticatedUser({ waitlisted: true, onboarding_completed: false })

      const { result } = renderAccount()

      await waitFor(() => {
        expect(result.current.initialized).toBe(true)
      })

      expect(mockNavigateReplace).toHaveBeenCalledWith('waitlist')
      expect(mockNavigateReplace).not.toHaveBeenCalledWith('onboarding')
    })
  })

  describe('orgs redirect', () => {
    it('redirects to /orgs when onboarding completed and no org memberships', async () => {
      setupAuthenticatedUser({ onboarding_completed: true })

      const { result } = renderAccount()

      await waitFor(() => {
        expect(result.current.initialized).toBe(true)
      })

      expect(mockNavigateReplace).toHaveBeenCalledWith('orgs')
    })

    it('does not redirect to /orgs when onboarding is not completed (prevents loop)', async () => {
      setupAuthenticatedUser({ onboarding_completed: false })

      const { result } = renderAccount()

      await waitFor(() => {
        expect(result.current.initialized).toBe(true)
      })

      expect(mockNavigateReplace).not.toHaveBeenCalledWith('orgs')
    })

    it('does not redirect to /orgs when already on orgs page', async () => {
      setupAuthenticatedUser({ onboarding_completed: true })
      mockRouterState.name = 'orgs'

      const { result } = renderAccount()

      await waitFor(() => {
        expect(result.current.initialized).toBe(true)
      })

      expect(mockNavigateReplace).not.toHaveBeenCalledWith('orgs')
    })

    it('does not redirect to /orgs when user has org memberships', async () => {
      setupAuthenticatedUser({ onboarding_completed: true })
      mockOrgState.organizations = [{ id: 'org-1', name: 'my-org', member: true }]

      const { result } = renderAccount()

      await waitFor(() => {
        expect(result.current.initialized).toBe(true)
      })

      expect(mockNavigateReplace).not.toHaveBeenCalledWith('orgs')
    })

    it('redirects to /orgs when orgs exist but none have membership', async () => {
      setupAuthenticatedUser({ onboarding_completed: true })
      mockOrgState.organizations = [
        { id: 'org-1', name: 'org-a', member: false },
        { id: 'org-2', name: 'org-b', member: false },
      ]

      const { result } = renderAccount()

      await waitFor(() => {
        expect(result.current.initialized).toBe(true)
      })

      expect(mockNavigateReplace).toHaveBeenCalledWith('orgs')
    })
  })

  describe('onboarding dismiss', () => {
    it('after dismissing onboarding with no orgs, redirects to /orgs', async () => {
      setupAuthenticatedUser({ onboarding_completed: false })

      const { result, rerender } = renderAccount()

      await waitFor(() => {
        expect(mockNavigateReplace).toHaveBeenCalledWith('onboarding')
      })
      expect(mockNavigateReplace).not.toHaveBeenCalledWith('orgs')

      // Dismiss onboarding and change route to trigger effect re-evaluation
      act(() => {
        result.current.dismissOnboarding()
      })
      mockNavigateReplace.mockClear()
      mockRouterState.name = 'some-page'
      rerender()

      await waitFor(() => {
        expect(mockNavigateReplace).toHaveBeenCalledWith('orgs')
      })
    })
  })

  describe('waitlist redirect', () => {
    it('redirects to /waitlist and blocks onboarding/orgs redirects', async () => {
      setupAuthenticatedUser({ waitlisted: true, onboarding_completed: false })

      const { result } = renderAccount()

      await waitFor(() => {
        expect(result.current.initialized).toBe(true)
      })

      expect(mockNavigateReplace).toHaveBeenCalledWith('waitlist')
      expect(mockNavigateReplace).not.toHaveBeenCalledWith('onboarding')
      expect(mockNavigateReplace).not.toHaveBeenCalledWith('orgs')
    })
  })

  describe('login redirect', () => {
    it('redirects to /login when not authenticated', async () => {
      setupUnauthenticated()

      const { result } = renderAccount()

      await waitFor(() => {
        expect(result.current.initialized).toBe(true)
      })

      expect(mockNavigateReplace).toHaveBeenCalledWith('login')
    })

    it('does not redirect a scoped embed route to /login', async () => {
      setupUnauthenticated()
      mockRouterState.name = 'embed_task'

      const { result } = renderAccount()

      await waitFor(() => {
        expect(result.current.initialized).toBe(true)
      })

      expect(mockNavigateReplace).not.toHaveBeenCalledWith('login')
    })
  })

  describe('waiting for org data', () => {
    it('does not redirect to /onboarding or /orgs until organizations are initialized', async () => {
      setupAuthenticatedUser({ onboarding_completed: false })
      mockOrgState.initialized = false
      mockOrgState.listLoaded = false

      const { result } = renderAccount()

      await waitFor(() => {
        expect(result.current.initialized).toBe(true)
      })

      expect(mockNavigateReplace).not.toHaveBeenCalledWith('onboarding')
      expect(mockNavigateReplace).not.toHaveBeenCalledWith('orgs')
    })

    // A failed list settles (`initialized`) with no orgs. That is "unknown",
    // not "no orgs": neither onboarding nor the picker may be forced on the
    // user because GET /organizations blipped.
    it.each([
      ['onboarding', { onboarding_completed: false }],
      ['orgs', { onboarding_completed: true }],
    ])('does not redirect to /%s when the org list failed', async (target, user) => {
      setupAuthenticatedUser(user)
      mockOrgState.initialized = true
      mockOrgState.listLoaded = false
      mockOrgState.organizations = []

      const { result } = renderAccount()
      await waitFor(() => expect(result.current.initialized).toBe(true))
      await waitFor(() => expect(result.current.user).toBeDefined())

      expect(mockNavigateReplace).not.toHaveBeenCalledWith(target)
    })
  })

  describe('org list identity', () => {
    it('loads the org list for the signed-in user without waiting for /status', async () => {
      setupAuthenticatedUser({ onboarding_completed: true })
      mockApiGet.mockImplementation(() => new Promise(() => {}))

      const { result } = renderAccount()
      await waitFor(() => expect(result.current.user).toBeDefined())

      expect(mockOrgState.userIds.at(-1)).toBe('user-1')
      expect(mockLoadOrganizations).not.toHaveBeenCalled()
    })

    it('does not load orgs for a waitlisted account', async () => {
      setupAuthenticatedUser({ waitlisted: true })

      const { result } = renderAccount()
      await waitFor(() => expect(result.current.user).toBeDefined())

      expect(mockOrgState.userIds.every((id) => id === '')).toBe(true)
    })
  })

  describe('org role', () => {
    it.each([
      ['owner', true, true],
      ['member', false, true],
      [undefined, false, false],
    ])('derives isOrgAdmin/isOrgMember from viewer_role %s', async (role, admin, member) => {
      setupAuthenticatedUser({ onboarding_completed: true })
      mockOrgState.organizations = [{ id: 'org-1', name: 'my-org', member: !!role, viewer_role: role }]
      // `owner` is the creator id and must not grant ownership by itself.
      mockOrgState.organization = { id: 'org-1', name: 'my-org', owner: 'user-1', viewer_role: role }

      const { result } = renderAccount()
      await waitFor(() => expect(result.current.user).toBeDefined())

      expect(result.current.isOrgAdmin).toBe(admin)
      expect(result.current.isOrgMember).toBe(member)
    })
  })

  describe('happy path - no redirects', () => {
    it('does not redirect when onboarding completed and has org memberships', async () => {
      setupAuthenticatedUser({ onboarding_completed: true })
      mockOrgState.organizations = [{ id: 'org-1', name: 'my-org', member: true }]

      const { result } = renderAccount()

      await waitFor(() => {
        expect(result.current.initialized).toBe(true)
      })

      expect(mockNavigateReplace).not.toHaveBeenCalled()
    })
  })
})

describe('logout', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    queryClient = new QueryClient()
    mockRouterState.meta = {}
    localStorage.clear()
    mockRouterState.name = 'org_chat'
    mockOrgState.initialized = true
    mockOrgState.listLoaded = true
    mockOrgState.organizations = [{ id: 'org-1', name: 'my-org', member: true }]
    setupDefaultApiResponses()
    mockV1AuthLogoutCreate.mockResolvedValue({ data: {} })
  })

  // `selected_org` is written per browser, not per user. Leaving it behind sent
  // the next person to sign in on this machine straight into an org they have
  // no membership in — a page of 403s and a blank org switcher.
  it('forgets the selected org so the next user does not inherit it', async () => {
    setupAuthenticatedUser({ onboarding_completed: true })
    localStorage.setItem(SELECTED_ORG_STORAGE_KEY, 'unmanned-org')

    const { result } = renderAccount()
    await waitFor(() => expect(result.current.initialized).toBe(true))

    await act(async () => {
      await result.current.onLogout()
    })

    expect(localStorage.getItem(SELECTED_ORG_STORAGE_KEY)).toBeNull()
    expect(mockV1AuthLogoutCreate).toHaveBeenCalledOnce()
    expect(mockV1AuthLogoutCreate).toHaveBeenCalledWith({
      get_url: true,
      redirect_uri: window.location.origin,
    })
  })
})

describe('session expiry wiring', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    queryClient = new QueryClient()
    mockRouterState.meta = {}
    mockRouterState.name = 'home'
    mockOrgState.initialized = true
    mockOrgState.listLoaded = true
    mockOrgState.organizations = [{ id: 'org-1', name: 'my-org', member: true }]
    mockConfigState.auth_provider = 'oidc'
    setupDefaultApiResponses()
    setupAuthenticatedUser({ onboarding_completed: true })
  })

  it('updates the handler config and rechecks a visible tab', async () => {
    const hook = renderAccount()
    await waitFor(() => expect(hook.result.current.user?.id).toBe('user-1'))

    expect(mockSessionExpirySetAuthProvider).toHaveBeenCalledWith('oidc')
    mockConfigState.auth_provider = 'regular'
    hook.rerender()
    expect(mockSessionExpirySetAuthProvider).toHaveBeenCalledWith('regular')

    Object.defineProperty(document, 'visibilityState', { value: 'visible', configurable: true })
    document.dispatchEvent(new Event('visibilitychange'))
    expect(mockSessionExpiryOnVisibilityChange).toHaveBeenCalledWith(true)

    mockSessionExpiryOnVisibilityChange.mockClear()
    hook.unmount()
    document.dispatchEvent(new Event('visibilitychange'))
    expect(mockSessionExpiryOnVisibilityChange).not.toHaveBeenCalled()
  })
})

describe('startup identity read', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    queryClient = new QueryClient()
    localStorage.clear()
    mockRouterState.name = 'org_bot_session'
    mockRouterState.meta = {}
    mockOrgState.initialized = true
    mockOrgState.organizations = [{ id: 'org-1', name: 'my-org', member: true }]
    setupDefaultApiResponses()
  })

  it('reads the viewer with one /auth/user request on app routes', async () => {
    setupAuthenticatedUser({ onboarding_completed: true })

    const { result } = renderAccount()
    await waitFor(() => expect(result.current.user?.id).toBe('user-1'))

    expect(mockV1AuthUserList).toHaveBeenCalledOnce()
    expect(mockV1AuthAuthenticatedList).not.toHaveBeenCalled()
  })

  it('keeps the authenticated check on sign-in pages', async () => {
    mockRouterState.name = 'login'
    mockRouterState.meta = { auth: true }
    setupUnauthenticated()

    const { result } = renderAccount()
    await waitFor(() => expect(result.current.initialized).toBe(true))

    expect(mockV1AuthAuthenticatedList).toHaveBeenCalledOnce()
    expect(mockV1AuthUserList).not.toHaveBeenCalled()
  })

  it('uses the identity read started before mount instead of a second request', async () => {
    const takeSpy = vi.spyOn(orgBotStartup, 'takeStartupIdentityRead').mockReturnValueOnce(
      Promise.resolve({ id: 'user-1', name: 'Test User', email: 'a@b.c', onboarding_completed: true } as any),
    )

    const { result } = renderAccount()
    await waitFor(() => expect(result.current.user?.id).toBe('user-1'))

    expect(mockV1AuthUserList).not.toHaveBeenCalled()
    expect(mockV1AuthAuthenticatedList).not.toHaveBeenCalled()
    takeSpy.mockRestore()
  })

  it('shows a retryable error instead of sign-in when the identity read fails', async () => {
    mockV1AuthUserList.mockRejectedValueOnce({ response: { status: 503 }, message: 'Service Unavailable' })

    const { result } = renderAccount()
    await waitFor(() => expect(result.current.identityError).toBeTruthy())

    expect(result.current.user).toBeUndefined()
    expect(mockNavigateReplace).not.toHaveBeenCalledWith('login')

    let resolveRetry: ((value: unknown) => void) | undefined
    mockV1AuthUserList.mockReturnValueOnce(new Promise((resolve) => { resolveRetry = resolve }))
    let retry: Promise<void> | undefined
    await act(async () => {
      retry = result.current.retryIdentity() as unknown as Promise<void>
    })

    // While the retry is in flight the error stays up; clearing it early
    // would look like "signed out" and trigger the sign-in redirect.
    expect(result.current.identityError).toBeTruthy()
    expect(mockNavigateReplace).not.toHaveBeenCalledWith('login')

    await act(async () => {
      resolveRetry?.({ data: { id: 'user-1', onboarding_completed: true } })
      await retry
    })

    expect(result.current.identityError).toBeUndefined()
    expect(result.current.user?.id).toBe('user-1')
    expect(mockNavigateReplace).not.toHaveBeenCalledWith('login')
  })

  it('drops all cached query data when the viewer signs out', async () => {
    setupAuthenticatedUser({ onboarding_completed: true })
    mockV1AuthLogoutCreate.mockResolvedValue({ data: {} })
    const { result } = renderAccount()
    await waitFor(() => expect(result.current.user?.id).toBe('user-1'))

    queryClient.setQueryData(['helix-org', 'my-org', 'bots', 'chief-of-staff'], { bot: { session_id: 'ses-1' } })

    await act(async () => {
      await result.current.onLogout()
    })

    expect(queryClient.getQueryData(['helix-org', 'my-org', 'bots', 'chief-of-staff'])).toBeUndefined()
  })

  it('loads account status and the org list only once a cold bot chat is ready', async () => {
    setupAuthenticatedUser({ onboarding_completed: true })
    let chatReady = false
    let release: (() => void) | undefined
    const readySpy = vi.spyOn(orgBotStartup, 'whenOrgBotChatReady').mockReturnValue(
      new Promise<void>((resolve) => { release = resolve }),
    )
    const readyHookSpy = vi.spyOn(orgBotStartup, 'useOrgBotChatReady').mockImplementation(() => chatReady)
    mockOrgState.userIds = []

    const { result, rerender } = renderAccount()
    await waitFor(() => expect(result.current.user?.id).toBe('user-1'))
    expect(mockApiGet).not.toHaveBeenCalledWith('/api/v1/status')
    expect(mockOrgState.userIds.every((id) => id === '')).toBe(true)

    chatReady = true
    await act(async () => { release?.() })
    rerender()
    await waitFor(() => expect(mockApiGet).toHaveBeenCalledWith('/api/v1/status'))
    expect(mockOrgState.userIds.at(-1)).toBe('user-1')
    readySpy.mockRestore()
    readyHookSpy.mockRestore()
  })

  it('keeps data loaded before the viewer resolved', async () => {
    let resolveUser: ((value: any) => void) | undefined
    mockV1AuthUserList.mockReturnValueOnce(new Promise((resolve) => { resolveUser = resolve }))
    const { result } = renderAccount()

    queryClient.setQueryData(['helix-org', 'my-org', 'bots', 'chief-of-staff'], { bot: { session_id: 'ses-1' } })
    await act(async () => {
      resolveUser?.({ data: { id: 'user-1', onboarding_completed: true } })
    })
    await waitFor(() => expect(result.current.user?.id).toBe('user-1'))

    expect(queryClient.getQueryData(['helix-org', 'my-org', 'bots', 'chief-of-staff'])).toEqual({ bot: { session_id: 'ses-1' } })
  })
})
