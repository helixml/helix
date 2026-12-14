import { fireEvent, render, screen, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import UserOrgSelector from './UserOrgSelector'

const mockOnLogout = vi.fn()
const mockNavigate = vi.fn()
const mockAccountState = {
  organization: null as null | { id?: string; name?: string },
  organizations: [] as Array<{ id?: string; name?: string; member?: boolean }>,
}
const mockRouterState = {
  name: 'orgs',
  params: {} as Record<string, string>,
}

vi.mock('../../hooks/useAccount', () => ({
  default: () => ({
    initialized: true,
    user: { name: 'Test User', email: 'test@example.com' },
    admin: false,
    onLogin: vi.fn(),
    onLogout: mockOnLogout,
    orgNavigate: vi.fn(),
    setMobileMenuOpen: vi.fn(),
    organizationTools: {
      organization: mockAccountState.organization,
      organizations: mockAccountState.organizations,
      orgID: null,
    },
  }),
}))

vi.mock('../../hooks/useRouter', () => ({
  default: () => ({
    name: mockRouterState.name,
    params: mockRouterState.params,
    meta: {},
    navigate: mockNavigate,
  }),
}))

vi.mock('../../hooks/useLightTheme', () => ({
  default: () => ({
    isLight: false,
    backgroundColor: '#000',
    panelColor: '#111',
    border: '1px solid #222',
    textColor: '#fff',
    textColorFaded: '#aaa',
  }),
}))

vi.mock('../../hooks/useThemeConfig', () => ({
  default: () => ({ drawerWidth: 320, smallDrawerWidth: 240 }),
}))

vi.mock('../../hooks/useIsBigScreen', () => ({ default: () => true }))
vi.mock('../../hooks/useIsPhone', () => ({ default: () => false }))
vi.mock('../../services/userService', () => ({ useGetConfig: () => ({ data: {} }) }))
vi.mock('../../contexts/settingsDialog', () => ({
  useSettingsDialog: () => ({ activeDialog: null, openDialog: vi.fn() }),
}))
vi.mock('../system/TokenUsageDisplay', () => ({ default: () => null }))
vi.mock('../system/LowCreditsDisplay', () => ({ default: () => null }))
vi.mock('../subscription/SubscriptionStatusBanner', () => ({ default: () => null }))
vi.mock('./LoginRegisterDialog', () => ({ default: () => null }))

describe('UserOrgSelector', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    localStorage.clear()
    mockAccountState.organization = null
    mockAccountState.organizations = []
    mockRouterState.name = 'orgs'
    mockRouterState.params = {}
  })

  it('asks for confirmation before signing out', () => {
    render(<UserOrgSelector sidebarVisible />)

    fireEvent.click(screen.getByRole('button', { name: 'Log out' }))

    expect(mockOnLogout).not.toHaveBeenCalled()
    const dialog = screen.getByRole('dialog')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Sign out' }))
    expect(mockOnLogout).toHaveBeenCalledOnce()
  })

  it('preserves a valid organization deep link and remembers its canonical slug', () => {
    mockRouterState.name = 'org_projects'
    mockRouterState.params = { org_id: 'org_perf' }
    mockAccountState.organizations = [
      { id: 'org_other', name: 'other', member: true },
      { id: 'org_perf', name: 'perf', member: true },
    ]

    render(<UserOrgSelector sidebarVisible />)

    expect(mockNavigate).not.toHaveBeenCalled()
    expect(localStorage.getItem('selected_org')).toBe('perf')
  })

  it('selects the first accessible organization on an orgless route', () => {
    mockAccountState.organizations = [
      { id: 'org_admin', name: 'admin-only', member: false },
      { id: 'org_perf', name: 'perf', member: true },
    ]

    render(<UserOrgSelector sidebarVisible />)

    expect(mockNavigate).toHaveBeenCalledWith('org_bot_session', {
      org_id: 'perf',
      bot_id: 'chief-of-staff',
    })
    expect(localStorage.getItem('selected_org')).toBe('perf')
  })

  it('leaves an inaccessible organization URL for access recovery to handle', () => {
    mockRouterState.name = 'org_projects'
    mockRouterState.params = { org_id: 'missing' }
    mockAccountState.organizations = [{ id: 'org_perf', name: 'perf', member: true }]

    render(<UserOrgSelector sidebarVisible />)

    expect(mockNavigate).not.toHaveBeenCalled()
    expect(localStorage.getItem('selected_org')).toBeNull()
  })
})
