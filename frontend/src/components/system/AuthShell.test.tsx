import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { useTheme } from '@mui/material/styles'
import createRouter from 'router5'
import { RouterProvider } from 'react-router5'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import useAccount from '../../hooks/useAccount'
import useRouter from '../../hooks/useRouter'
import useSnackbar from '../../hooks/useSnackbar'
import type { IApplicationRoute } from '../../router'
import AuthShell from './AuthShell'

const mocks = vi.hoisted(() => ({
  authenticated: vi.fn(),
  config: vi.fn(),
  updateColorScheme: vi.fn().mockResolvedValue(undefined),
}))

vi.mock('../../hooks/useApi', () => ({
  default: () => ({
    get: vi.fn(),
    post: vi.fn(),
    getApiClient: () => ({
      v1AuthAuthenticatedList: mocks.authenticated,
      v1ConfigList: mocks.config,
      v1UsersMeColorSchemeUpdate: mocks.updateColorScheme,
    }),
  }),
}))

function AuthProbe() {
  const account = useAccount()
  const router = useRouter()
  const snackbar = useSnackbar()
  const theme = useTheme()

  return (
    <div>
      <div>{account.initialized ? 'Account initialized' : 'Account initializing'}</div>
      <div>Route: {router.name}</div>
      <div>Theme: {theme.palette.mode}</div>
      <button onClick={() => snackbar.success('Settings saved')}>Notify</button>
    </div>
  )
}

describe('AuthShell provider composition', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    localStorage.clear()
    localStorage.setItem('themeMode', 'dark')
    mocks.config.mockResolvedValue({
      data: {
        edition: 'enterprise',
        deployment_id: 'unknown',
      },
    })
  })

  it('initializes auth routes with account, theme, loading, snackbar, and license providers', async () => {
    let resolveAuthentication: ((value: { data: { authenticated: boolean } }) => void) | undefined
    mocks.authenticated.mockReturnValue(new Promise((resolve) => {
      resolveAuthentication = resolve
    }))

    const router = createRouter([{ name: 'login', path: '/login' }])
    router.start('/login')
    const appRoute = {
      name: 'login',
      path: '/login',
      params: {},
      meta: { auth: true },
      render: () => <AuthProbe />,
    } as IApplicationRoute

    render(
      <QueryClientProvider client={new QueryClient()}>
        <RouterProvider router={router}>
          <AuthShell appRoute={appRoute} />
        </RouterProvider>
      </QueryClientProvider>,
    )

    expect(await screen.findByText('loading...')).toBeInTheDocument()
    expect(await screen.findByText('Get a License Key to use Helix', { exact: false })).toBeInTheDocument()

    resolveAuthentication?.({ data: { authenticated: false } })

    expect(await screen.findByText('Account initialized')).toBeInTheDocument()
    await waitFor(() => expect(screen.queryByText('loading...')).not.toBeInTheDocument())
    expect(screen.getByText('Route: login')).toBeInTheDocument()
    expect(screen.getByText('Theme: dark')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Notify' }))
    expect(await screen.findByText('Settings saved')).toBeInTheDocument()
  })
})
