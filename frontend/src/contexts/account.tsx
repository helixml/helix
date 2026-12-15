import { createContext, FC, useCallback, useEffect, useMemo, useRef, useState, useContext, ReactNode } from 'react'
import useApi from '../hooks/useApi'
import { extractErrorMessage } from '../hooks/useErrorCallback'
import useLoading from '../hooks/useLoading'
import useRouter from '../hooks/useRouter'
import useSnackbar from '../hooks/useSnackbar'
import useOrganizations, { IOrganizationTools, defaultOrganizationTools } from '../hooks/useOrganizations'
import { useGetConfig } from '../services/userService'
import { useQueryClient } from '@tanstack/react-query'
import { discardStartupReads, takeStartupIdentityRead, whenOrgBotChatReady } from '../utils/orgBotStartup'

import {
  IApiKey,
  IHelixModel,
  IKeycloakUser,
  IUserConfig,
  IProviderEndpoint,
} from '../types'
import { TypesFrontendLicenseInfo, TypesServerConfigForFrontend } from '../api/api'
import { clearSelectedOrg } from '../utils/localStorage'
import { isSignInExemptRoute, sessionExpiry } from '../utils/sessionExpiry'
import { isEmbedRouteName } from '../utils/organizations'

// Scoped-key views deliberately see an empty org list, so account-level
// recovery redirects must not replace their single-purpose UI.
const isSinglePurposeRoute = (routeName?: string) =>
  isEmbedRouteName(routeName) || routeName === 'artifact_viewer'

export interface IAccountContext {
  initialized: boolean,
  // Set when the startup identity read failed for a reason other than
  // "signed out" (network, 5xx). The UI offers a retry instead of sign-in.
  identityError?: string,
  retryIdentity: () => void,
  credits: number,
  admin: boolean,
  organizationTools: IOrganizationTools,
  isOrgAdmin: boolean,
  isOrgMember: boolean,
  user?: IKeycloakUser,
  userMeta?: { slug: string },  // User metadata including slug for GitHub-style URLs
  loggingOut?: boolean,
  serverConfig: TypesServerConfigForFrontend,
  license?: TypesFrontendLicenseInfo,
  userConfig: IUserConfig,
  appApiKeys: IApiKey[],
  mobileMenuOpen: boolean,
  setMobileMenuOpen: (val: boolean) => void,
  showLoginWindow: boolean,
  setShowLoginWindow: (val: boolean) => void,
  onLogin: () => void,
  onLogout: () => void,
  loadApiKeys: (queryParams?: Record<string, string>) => void,
  addAppAPIKey: (appId: string) => Promise<void>,
  loadAppApiKeys: (appId: string) => Promise<void>,
  models: IHelixModel[],
  hasImageModels: boolean,
  // an org aware navigate function that will prepend `org_` to the route name
  // and include the org_id in the params if we are currently looking at an org
  orgNavigate: (routeName: string, params?: Record<string, string | undefined>, queryParams?: Record<string, string>) => void,
  // Dismiss onboarding for this page session (resets on refresh)
  dismissOnboarding: () => void,
}

export const AccountContext = createContext<IAccountContext>({
  initialized: false,
  retryIdentity: () => { },
  credits: 0,
  admin: false,
  organizationTools: defaultOrganizationTools,
  isOrgAdmin: false,
  isOrgMember: false,
  loggingOut: false,
  serverConfig: {},
  userConfig: {},
  appApiKeys: [],
  mobileMenuOpen: false,
  setMobileMenuOpen: () => { },
  showLoginWindow: false,
  setShowLoginWindow: () => { },
  onLogin: () => { },
  onLogout: () => { },
  loadApiKeys: () => { },
  addAppAPIKey: async () => { },
  loadAppApiKeys: async () => { },
  models: [],
  hasImageModels: false,
  orgNavigate: () => {},
  dismissOnboarding: () => {},
})

export const useAccount = () => {
  return useContext(AccountContext);
};

export const useAccountContext = (): IAccountContext => {
  const api = useApi()
  const snackbar = useSnackbar()
  const loading = useLoading()
  const router = useRouter()
  const organizationTools = useOrganizations()
  // Keep a ref to organizationTools so that orgNavigate always reads the latest
  // state, even when called from stale closures (e.g. React.memo'd components
  // that captured an old onTaskClick → old orgNavigate).
  const organizationToolsRef = useRef(organizationTools)
  organizationToolsRef.current = organizationTools
  const [ admin, setAdmin ] = useState(false)
  const [ mobileMenuOpen, setMobileMenuOpen ] = useState(false)
  const [ showLoginWindow, setShowLoginWindow ] = useState(false)
  const [ initialized, setInitialized ] = useState(false)
  const [ user, setUser ] = useState<IKeycloakUser>()
  const [ identityError, setIdentityError ] = useState<string>()
  const queryClient = useQueryClient()
  const [ userMeta, setUserMeta ] = useState<{ slug: string }>()
  const [ credits, setCredits ] = useState(0)
  const [ loggingOut, setLoggingOut ] = useState(false)
  const [ userConfig, setUserConfig ] = useState<IUserConfig>({})
  const [ license, setLicense ] = useState<TypesFrontendLicenseInfo | undefined>(undefined)

  // Server config via React Query — single source of truth.
  // Default staleTime=0 means data refetches on mount (e.g. Login page after logout).
  const { data: configData } = useGetConfig()
  const serverConfig: TypesServerConfigForFrontend = configData ?? {}

  const [apiKeys, setApiKeys] = useState<IApiKey[]>([])
  const [appApiKeys, setAppApiKeys] = useState<IApiKey[]>([])
  const [models, setModels] = useState<IHelixModel[]>([])
  const [providerEndpoints, setProviderEndpoints] = useState<IProviderEndpoint[]>([])
  const [hasImageModels, setHasImageModels] = useState(false)


  const isOrgAdmin = useMemo(() => {
    if(admin) return true
    if(!organizationTools.organization) return false
    if(!user) return false
    return organizationTools.organization?.memberships?.some(
      m => m.user_id === user?.id && m.role === 'owner'
    ) ? true : false
  }, [
    admin,
    organizationTools.organization,
    user,
  ])

  const isOrgMember = useMemo(() => {
    if(admin) return true
    if(isOrgAdmin) return true
    if(!user) return false
    if(!organizationTools.organization) return false
    return organizationTools.organization?.memberships?.some(
      m => m.user_id === user?.id
    ) ? true : false
  }, [
    admin,
    organizationTools.organization,
    user,
    isOrgAdmin,
  ])


  const loadStatus = useCallback(async () => {
    try {
      const statusResult = await api.get('/api/v1/status')
      if (!statusResult) return
      setCredits(statusResult.credits)
      setAdmin(statusResult.admin)
      setUserConfig(statusResult.config)
      setLicense(statusResult.license)
      if (statusResult.slug) {
        setUserMeta({ slug: statusResult.slug })
      }
      await organizationTools.loadOrganizations()
    } catch (error) {
      console.error('Error loading status:', error)
      // Don't propagate error - allow app to continue functioning
    }
  }, [])

  const loadApiKeys = useCallback(async (params: Record<string, string> = {}) => {
    // This function is kept for backward compatibility but now relies on React Query
    // The actual loading is handled by the useGetUserAPIKeys hook
  }, [])

  const loadAppApiKeys = useCallback(async (appId: string) => {
    const result = await api.get<IApiKey[]>('/api/v1/api_keys', {
      params: {
        types: 'app',
        app_id: appId,
      },
    })
    if (!result) return
    setAppApiKeys(result)
  }, [])

  /**
   * Adds a new API key for the app
   */
  const addAppAPIKey = useCallback(async (appId: string) => {
    try {
      const res = await api.post('/api/v1/api_keys', {
        name: `api key ${apiKeys.length + 1}`,
        type: 'app',
        app_id: appId,
      }, {}, {
        snackbar: true,
      })

      if (!res) return

      snackbar.success('API Key added')

      await loadAppApiKeys(appId)
    } catch (error) {
      console.error('Error adding API key:', error)
      snackbar.error('Failed to add API key')
    }
  }, [
    api,
    snackbar,
    apiKeys,
    loadAppApiKeys,
  ])

  const onLogin = useCallback(async () => {
    try {
      // Use redirect: 'manual' to prevent fetch from following cross-origin redirects
      // which would fail due to CORS when redirecting to Keycloak
      const response = await fetch(`/api/v1/auth/login`, {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
        },
        body: JSON.stringify({
          redirect_uri: window.location.href,
        }),
        redirect: 'manual',
      });

      // With redirect: 'manual', a 302 response becomes type: 'opaqueredirect'
      // We can't read the Location header, but response.url contains the redirect target
      if (response.type === 'opaqueredirect') {
        // For opaque redirects, we need to get the URL from the server differently
        // The response.url will be empty for opaque redirects, so we make another request
        // to get the redirect URL as JSON
        const urlResponse = await fetch(`/api/v1/auth/login?get_url=true`, {
          method: 'POST',
          headers: {
            'Content-Type': 'application/json',
          },
          body: JSON.stringify({
            redirect_uri: window.location.href,
          }),
        });
        if (urlResponse.ok) {
          const data = await urlResponse.json();
          if (data.url) {
            window.location.href = data.url;
          }
        }
      } else if (response.redirected) {
        window.location.href = response.url;
      }
    } catch (e) {
      const errorMessage = extractErrorMessage(e)
      console.error(errorMessage)
      snackbar.error(errorMessage)
    }
  }, [
    api,
    snackbar,
  ])

  const onLogout = useCallback(async () => {
    setLoggingOut(true)
    setUser(undefined)
    sessionExpiry.setSignedIn(false)

    // `selected_org` is a per-browser value, not a per-user one. Leaving it
    // behind navigated the next person to sign in on this browser straight
    // into an org they have no membership in — a page of 403s and a dead org
    // switcher — so forget it as part of signing out.
    clearSelectedOrg()

    try {
      const response = await api.getApiClient().v1AuthLogoutCreate({
        get_url: true,
        redirect_uri: window.location.origin,
      })
      if (response.data.url) {
        window.location.href = response.data.url
      }
    } catch (e) {
      const errorMessage = extractErrorMessage(e)
      console.error(errorMessage)
      snackbar.error(errorMessage)
    }
  }, [
    snackbar,
  ])

  const initialize = useCallback(async () => {
    loading.setLoading(true)

    // Check for logout reason and show snackbar
    const logoutReason = localStorage.getItem('logout_reason')
    if (logoutReason) {
      snackbar.error(logoutReason)
      localStorage.removeItem('logout_reason')
    }

    // Kept until this read has an answer: clearing it early would look like
    // "signed out" for a moment and trigger the sign-in redirect.
    let nextIdentityError: string | undefined
    try {
      const client = api.getApiClient()
      let user: IKeycloakUser | undefined
      if (router.meta.auth) {
        // Sign-in pages expect a signed-out visitor; ask without a 401.
        const authenticated = await client.v1AuthAuthenticatedList()
        if (authenticated.data.authenticated) {
          user = (await client.v1AuthUserList()).data as IKeycloakUser
        }
      } else {
        // App pages expect a signed-in viewer: one read that both checks the
        // session and returns the user. 401/403 means signed out.
        try {
          const startupRead = takeStartupIdentityRead()
          user = startupRead
            ? await startupRead
            : (await client.v1AuthUserList()).data as IKeycloakUser
        } catch (e: any) {
          const status = e?.response?.status
          if (status !== 401 && status !== 403) throw e
        }
      }
      if (user) {
        const win = (window as any)
        if (win.setUser) {
          win.setUser(user)
        }

        if (win.$crisp) {
          win.$crisp.push(['set', 'user:email', user?.email])
          if (user?.name) {
            win.$crisp.push(['set', 'user:nickname', user?.name])
          }
        }

        setUser(user)
        sessionExpiry.setSignedIn(true)
      }
    } catch (e) {
      const errorMessage = extractErrorMessage(e)
      console.error(errorMessage)

      // Don't show snackbars for auth errors (401/403) to avoid scary red error messages
      // when tokens expire naturally. The auth error detection logic matches useApi.ts
      const isAuthError = (error: any): boolean => {
        // Check status code
        if (error.response?.status === 401 || error.response?.status === 403) {
          return true
        }

        // Check error message for common auth failure patterns
        const errorMsg = errorMessage.toLowerCase()
        const authErrorPatterns = [
          'unauthorized',
          'token expired',
          'token invalid',
          'authentication failed',
          'access denied',
          'forbidden',
          'not authenticated',
          'invalid token',
          'expired token'
        ]

        return authErrorPatterns.some(pattern => errorMsg.includes(pattern))
      }

      if (!isAuthError(e)) {
        // Not a sign-in problem: keep the viewer on this page with a retry
        // rather than bouncing them to sign-in.
        nextIdentityError = errorMessage || 'Could not load your account.'
      }
    } finally {
      setIdentityError(nextIdentityError)
      loading.setLoading(false)
      setInitialized(true)
    }
  }, [])

  const orgNavigate = (routeName: string, params: Record<string, string | undefined> = {}, queryParams?: Record<string, string>) => {
    // All routes are now org-scoped, so always prepend org_ and include org_id
    let targetRouteName = routeName
    if (!routeName.startsWith('org_')) {
      targetRouteName = `org_${routeName}`
    }

    // Prefer explicit param → loaded org name → org slug already in the current URL
    // → first org from the loaded list. Each fallback covers a race the previous one
    // misses (e.g. clicking from /files where the URL has no org slug, before the
    // current-org context resolves). Without all four, a missing org_id surfaces as
    // a router5 "Cannot build path … requires missing parameters { org_id }" crash.
    const currentUrlOrgId = window.location.pathname.match(/^\/orgs\/([^/]+)/)?.[1]
    const firstOrgSlug = organizationToolsRef.current.organizations?.[0]?.name
    const useOrgID = params.org_id
      || organizationToolsRef.current.organization?.name
      || currentUrlOrgId
      || firstOrgSlug

    if (!useOrgID) {
      // No org context anywhere — send the user to the org picker rather than
      // throwing a router5 "missing parameter" error that crashes the page.
      console.warn('orgNavigate: no org_id resolvable, redirecting to /orgs', { routeName, params })
      router.navigate('orgs', {})
      return
    }

    const targetParams = {
      ...params,
      org_id: useOrgID,
    }

    // Add query params if provided
    const finalParams = queryParams ? { ...targetParams, ...queryParams } : targetParams

    router.navigate(targetRouteName, finalParams)
  }

  useEffect(() => {
    initialize()
  }, [])

  // Cached query data belongs to the viewer who loaded it. When the signed-in
  // viewer changes or signs out without a page reload, drop all of it so no
  // component can render another viewer's bots, sessions or messages.
  const cacheViewerRef = useRef<string | undefined>(undefined)
  useEffect(() => {
    const viewerID = user?.id
    if (cacheViewerRef.current && cacheViewerRef.current !== viewerID) {
      discardStartupReads()
      queryClient.clear()
    }
    cacheViewerRef.current = viewerID
  }, [user?.id])


  useEffect(() => {
    if (!user) return
    // A cold Org Bot chat link loads status (and the org list) only once the
    // chat has started its own reads.
    let cancelled = false
    void whenOrgBotChatReady().then(() => {
      if (!cancelled) loadStatus()
    })
    return () => { cancelled = true }
    // Server config is loaded via React Query (useGetConfig) automatically
  }, [user])

  useEffect(() => {
    sessionExpiry.setRouteName(router.name)
  }, [router.name])

  useEffect(() => {
    sessionExpiry.setAuthProvider(serverConfig.auth_provider)
  }, [serverConfig.auth_provider])

  useEffect(() => {
    const onVisibilityChange = () => {
      sessionExpiry.onVisibilityChange(document.visibilityState === 'visible')
    }
    document.addEventListener('visibilitychange', onVisibilityChange)
    return () => document.removeEventListener('visibilitychange', onVisibilityChange)
  }, [])

  // Redirect to login page if not authenticated
  useEffect(() => {
    if (!initialized) return
    if (user) return
    if (identityError) return
    // Embed routes authenticate with a task/session-scoped API key rather than
    // an account cookie. The embed UI can load its bound resource even though
    // account initialization intentionally produces no normal signed-in user.
    if (isSignInExemptRoute(router.name)) return

    // Save current URL for post-login redirect
    const currentPath = window.location.pathname + window.location.search
    if (currentPath !== '/' && currentPath !== '/notfound' && currentPath !== '/login') {
      localStorage.setItem('login_redirect_url', currentPath)
    }

    router.navigateReplace('login')
  }, [initialized, user, router.name, identityError])

  // Redirect to waitlist page immediately if user is waitlisted (before loading anything else)
  useEffect(() => {
    if (!initialized || !user) return
    if (router.name === 'waitlist') return
    if (!user.waitlisted) return

    router.navigateReplace('waitlist')
  }, [initialized, user, router.name])

  // Dismiss onboarding for this page session (in-memory, resets on refresh)
  const onboardingDismissedRef = useRef(false)
  const dismissOnboarding = useCallback(() => {
    onboardingDismissedRef.current = true
  }, [])

  // Redirect to onboarding if user hasn't completed it and has no orgs
  useEffect(() => {
    if (!initialized || !user) return
    // Don't redirect if user is waitlisted (waitlist takes priority)
    if (user.waitlisted) return
    // Don't redirect if already on onboarding page
    if (router.name === 'onboarding') return
    // Never replace a scoped-key view with account onboarding.
    if (isSinglePurposeRoute(router.name)) return
    // Don't redirect if onboarding is already completed
    if (user.onboarding_completed) return
    // Don't redirect if user dismissed onboarding this session
    if (onboardingDismissedRef.current) return
    // Wait for organizations to be loaded before deciding
    if (!organizationTools.initialized) return
    // Don't redirect if user already has organizations (not a fresh account)
    if (organizationTools.organizations.length > 0) return

    router.navigateReplace('onboarding')
  }, [initialized, user, router.name, organizationTools.organizations.length, organizationTools.initialized])

  // Redirect to orgs page if user has no org memberships
  // Only redirect if onboarding is completed (or dismissed) to avoid a loop with /onboarding
  useEffect(() => {
    if (!initialized || !user) return
    if (user.waitlisted) return
    if (!organizationTools.initialized) return
    if (router.name === 'orgs') return
    // Same reason as the onboarding redirect above.
    if (isSinglePurposeRoute(router.name)) return
    // Don't redirect to /orgs if onboarding hasn't been completed yet — let the
    // onboarding redirect above handle the flow instead
    if (!user.onboarding_completed && !onboardingDismissedRef.current) return
    const hasMembership = organizationTools.organizations.some(org => org.member !== false)
    if (hasMembership) return

    router.navigateReplace('orgs')
  }, [initialized, user, router.name, organizationTools.organizations, organizationTools.initialized])

  return {
    initialized,
    identityError,
    retryIdentity: initialize,
    user,
    userMeta,
    admin,
    loggingOut,
    serverConfig,
    license,
    userConfig,
    mobileMenuOpen,
    setMobileMenuOpen,
    showLoginWindow,
    setShowLoginWindow,
    credits,
    appApiKeys,
    onLogin,
    onLogout,
    loadApiKeys,
    addAppAPIKey,
    loadAppApiKeys,
    models,
    organizationTools,
    isOrgAdmin,
    isOrgMember,
    hasImageModels,
    orgNavigate,
    dismissOnboarding,
  }
}

export const AccountContextProvider = ({ children }: { children: ReactNode }) => {
  const value = useAccountContext()
  return (
    <AccountContext.Provider value={value}>
      {children}
    </AccountContext.Provider>
  )
}
