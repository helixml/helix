import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'

// Startup sequencing for the Projects page. The real useOrganizations,
// useListProjects and useGitRepositories run against a mocked API client, so
// these tests see the actual request order. Anything not configured resolves
// to an empty list.

const mocks = vi.hoisted(() => {
  const handlers: Record<string, (...args: any[]) => Promise<any>> = {}
  const calls: Array<{ method: string; args: any[] }> = []
  const client = new Proxy({}, {
    get: (_target, method: string) => (...args: any[]) => {
      calls.push({ method, args })
      return handlers[method] ? handlers[method](...args) : Promise.resolve({ data: [] })
    },
  })
  return {
    handlers,
    calls,
    client,
    router: { name: 'org_projects', params: {} as Record<string, string> },
  }
})

const callsTo = (method: string) => mocks.calls.filter((call) => call.method === method)

const never = () => new Promise<never>(() => {})

const deferred = <T,>() => {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((next) => {
    resolve = next
  })
  return { promise, resolve }
}

vi.mock('../hooks/useApi', () => ({
  default: () => ({ getApiClient: () => mocks.client }),
}))

vi.mock('../hooks/useRouter', () => ({
  default: () => ({
    name: mocks.router.name,
    params: mocks.router.params,
    navigate: vi.fn(),
    navigateReplace: vi.fn(),
    removeParams: vi.fn(),
    setParams: vi.fn(),
    mergeParams: vi.fn(),
  }),
}))

vi.mock('../hooks/useSnackbar', () => ({
  default: () => ({ success: vi.fn(), error: vi.fn(), info: vi.fn() }),
}))

// The account context, reduced to what Projects reads, with the real org hook.
vi.mock('../hooks/useAccount', async () => {
  const { default: useOrganizations } = await vi.importActual<typeof import('../hooks/useOrganizations')>(
    '../hooks/useOrganizations',
  )
  return {
    default: () => ({
      initialized: true,
      user: { id: 'user-1' },
      organizationTools: useOrganizations('user-1'),
      orgNavigate: vi.fn(),
      setShowLoginWindow: vi.fn(),
    }),
  }
})

vi.mock('../hooks/useSubscriptionGate', () => ({
  default: () => ({ paywallActive: false, navigateToBilling: vi.fn() }),
}))
vi.mock('../contexts/settingsDialog', () => ({
  useSettingsDialog: () => ({ openDialog: vi.fn() }),
}))
vi.mock('../services/helixOrgService', () => ({
  useHelixOrgSettings: () => ({ data: undefined }),
}))
vi.mock('../components/system/Page', () => ({
  default: ({ children }: { children: ReactNode }) => <div>{children}</div>,
}))
vi.mock('../components/subscription/Paywall', () => ({
  default: ({ children }: { children: ReactNode }) => <div>{children}</div>,
}))
vi.mock('../components/helix-org/HelixOrgTopNav', () => ({ default: () => null }))
vi.mock('../components/project/ProjectsListView', () => ({
  default: ({ isLoading, projects, onCreateEmpty }: { isLoading: boolean; projects: any[]; onCreateEmpty: () => void }) => (
    <div>
      <div data-testid="projects" data-loading={String(isLoading)}>
        {projects.map((project) => project.name).join(',')}
      </div>
      <button onClick={onCreateEmpty}>Create empty project</button>
    </div>
  ),
}))
vi.mock('../components/project/RepositoriesListView', () => ({
  default: ({ loading, repositories }: { loading: boolean; repositories: any[] }) => (
    <div data-testid="repositories" data-loading={String(!!loading)}>
      {repositories.map((repo) => repo.name).join(',')}
    </div>
  ),
}))
vi.mock('../components/project/CreateProjectDialog', () => ({
  default: ({ reposLoading }: { reposLoading: boolean }) => (
    <div data-testid="create-dialog" data-repos-loading={String(reposLoading)} />
  ),
}))
vi.mock('../components/project/GuidelinesView', () => ({ default: () => null }))
vi.mock('../components/project/CreateRepositoryDialog', () => ({ default: () => null }))
vi.mock('../components/project/LinkExternalRepositoryDialog', () => ({ default: () => null }))
vi.mock('../components/project/BrowseProvidersDialog', () => ({ default: () => null }))
vi.mock('../components/project/AgentSelectionModal', () => ({ default: () => null }))
vi.mock('../components/project/SampleProjectWizard', () => ({ default: () => null }))

import Projects from './Projects'

const ORGS = [
  { id: 'org-1', name: 'helix', member: true, viewer_role: 'member' },
  { id: 'org-2', name: 'other', member: true, viewer_role: 'owner' },
  { id: 'org-3', name: 'third', member: true, viewer_role: 'member' },
]

function renderProjects() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={queryClient}>
      <Projects />
    </QueryClientProvider>,
  )
}

const ROSTER_METHODS = [
  'v1OrganizationsMembersDetail',
  'v1OrganizationsRolesDetail',
  'v1OrganizationsTeamsDetail',
  'v1OrganizationsTeamsMembersDetail',
]

beforeEach(() => {
  mocks.calls.length = 0
  for (const key of Object.keys(mocks.handlers)) delete mocks.handlers[key]
  mocks.router.params = { org_id: 'helix' }
  mocks.handlers.v1OrganizationsList = async () => ({ data: ORGS })
  // The selected org's detail and every roster stay unresolved for the
  // whole test: nothing on this page may wait for them.
  mocks.handlers.v1OrganizationsDetail = never
  for (const method of ROSTER_METHODS) mocks.handlers[method] = never
  mocks.handlers.v1ProjectsList = async () => ({ data: [{ id: 'prj-1', name: 'Org project' }] })
  mocks.handlers.v1GitRepositoriesList = async () => ({ data: [{ id: 'repo-1', name: 'org-repo' }] })
})

describe('Projects startup sequencing', () => {
  it('lists projects once the org list resolves, while org detail and rosters are unresolved', async () => {
    renderProjects()

    await waitFor(() => expect(screen.getByTestId('projects')).toHaveTextContent('Org project'))
    expect(callsTo('v1ProjectsList').map((call) => call.args[0])).toEqual([{ organization_id: 'org-1' }])

    // Detail was asked for and is still pending; it did not gate projects.
    expect(callsTo('v1OrganizationsDetail').map((call) => call.args[0])).toEqual(['org-1'])
    // No roster of any org — selected or not — was read.
    for (const method of ROSTER_METHODS) expect(callsTo(method)).toEqual([])
    // The projects view doesn't need repositories.
    expect(callsTo('v1GitRepositoriesList')).toEqual([])
  })

  it('requests nothing org-scoped until the list resolves the org, and never falls back to the personal owner', async () => {
    const list = deferred<{ data: typeof ORGS }>()
    mocks.handlers.v1OrganizationsList = () => list.promise
    mocks.router.params = { org_id: 'helix', tab: 'repositories' }

    renderProjects()
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20))
    })

    expect(callsTo('v1ProjectsList')).toEqual([])
    expect(callsTo('v1GitRepositoriesList')).toEqual([])

    await act(async () => {
      list.resolve({ data: ORGS })
    })

    await waitFor(() => expect(screen.getByTestId('repositories')).toHaveTextContent('org-repo'))
    expect(callsTo('v1GitRepositoriesList').map((call) => call.args[0])).toEqual([
      { owner_id: undefined, organization_id: 'org-1', repo_type: undefined },
    ])
    expect(callsTo('v1ProjectsList').map((call) => call.args[0])).toEqual([{ organization_id: 'org-1' }])
  })

  it('offers a retry instead of a spinner when the org list fails on an org route', async () => {
    mocks.handlers.v1OrganizationsList = async () => {
      throw Object.assign(new Error('Request failed with status code 500'), { response: { status: 500 } })
    }

    renderProjects()

    const retry = await screen.findByRole('button', { name: 'Retry' })
    expect(callsTo('v1ProjectsList')).toEqual([])

    mocks.handlers.v1OrganizationsList = async () => ({ data: ORGS })
    fireEvent.click(retry)

    await waitFor(() => expect(screen.getByTestId('projects')).toHaveTextContent('Org project'))
    expect(callsTo('v1ProjectsList').map((call) => call.args[0])).toEqual([{ organization_id: 'org-1' }])
  })

  it('shows first-open loading on the repositories tab until repositories arrive', async () => {
    const repos = deferred<{ data: any[] }>()
    mocks.handlers.v1GitRepositoriesList = () => repos.promise
    mocks.router.params = { org_id: 'helix', tab: 'repositories' }

    renderProjects()

    await waitFor(() => expect(callsTo('v1GitRepositoriesList')).toHaveLength(1))
    expect(screen.getByTestId('repositories')).toHaveAttribute('data-loading', 'true')

    await act(async () => {
      repos.resolve({ data: [{ id: 'repo-1', name: 'org-repo' }] })
    })
    await waitFor(() => expect(screen.getByTestId('repositories')).toHaveAttribute('data-loading', 'false'))
  })

  it('loads repositories for the create project dialog on its first open', async () => {
    renderProjects()
    await waitFor(() => expect(callsTo('v1ProjectsList')).toHaveLength(1))
    expect(callsTo('v1GitRepositoriesList')).toEqual([])

    fireEvent.click(screen.getByRole('button', { name: 'Create empty project' }))

    await waitFor(() => expect(callsTo('v1GitRepositoriesList')).toHaveLength(1))
    expect(callsTo('v1GitRepositoriesList')[0].args[0]).toMatchObject({ organization_id: 'org-1' })
    expect(await screen.findByTestId('create-dialog')).toBeInTheDocument()
  })

  it('uses the personal owner listing only on routes without an org', async () => {
    mocks.router.params = { tab: 'repositories' }

    renderProjects()

    await waitFor(() => expect(callsTo('v1GitRepositoriesList')).toHaveLength(1))
    expect(callsTo('v1GitRepositoriesList')[0].args[0]).toMatchObject({ owner_id: 'user-1', organization_id: undefined })
    expect(callsTo('v1ProjectsList').map((call) => call.args[0])).toEqual([{ organization_id: undefined }])
  })
})
