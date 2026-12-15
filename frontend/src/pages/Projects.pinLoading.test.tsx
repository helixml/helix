import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'

import Projects from './Projects'

const mocks = vi.hoisted(() => ({
  pinsLoading: true,
}))

vi.mock('../hooks/useAccount', () => ({
  default: () => ({
    initialized: true,
    user: { id: 'user-1' },
    organizationTools: {
      listLoaded: true,
      orgID: 'helix',
      organization: { id: 'org-1', name: 'helix' },
    },
    orgNavigate: vi.fn(),
    setShowLoginWindow: vi.fn(),
  }),
}))

vi.mock('../hooks/useRouter', () => ({
  default: () => ({ params: {}, removeParams: vi.fn() }),
}))

vi.mock('../hooks/useSnackbar', () => ({
  default: () => ({
    success: vi.fn(),
    error: vi.fn(),
    info: vi.fn(),
  }),
}))

vi.mock('../hooks/useApi', () => ({
  default: () => ({ getApiClient: vi.fn() }),
}))

vi.mock('../hooks/useSubscriptionGate', () => ({
  default: () => ({ paywallActive: false, navigateToBilling: vi.fn() }),
}))

vi.mock('../contexts/settingsDialog', () => ({
  useSettingsDialog: () => ({ openDialog: vi.fn() }),
}))

vi.mock('../services', () => ({
  useListProjects: () => ({
    data: [{ id: 'project-pinned', name: 'Pinned project' }],
    isLoading: false,
    error: null,
  }),
  useListSampleProjects: () => ({ data: [] }),
  useInstantiateSampleProject: () => ({ isPending: false, mutateAsync: vi.fn() }),
  usePinnedProjectIds: () => ({
    data: mocks.pinsLoading ? undefined : ['project-pinned'],
    isLoading: mocks.pinsLoading,
  }),
  usePinProject: () => ({ mutate: vi.fn() }),
  useUnpinProject: () => ({ mutate: vi.fn() }),
}))

vi.mock('../services/gitRepositoryService', () => ({
  useGitRepositories: () => ({ data: [], isLoading: false }),
}))

vi.mock('../services/helixOrgService', () => ({
  useHelixOrgSettings: () => ({ data: undefined }),
}))

vi.mock('../components/system/Page', () => ({
  default: ({ children }: { children: React.ReactNode }) => <div>{children}</div>,
}))

vi.mock('../components/subscription/Paywall', () => ({
  default: ({ children }: { children: React.ReactNode }) => <div>{children}</div>,
}))

vi.mock('../components/project/ProjectsListView', () => ({
  default: ({ isLoading, pinnedProjectIds }: { isLoading: boolean; pinnedProjectIds: string[] }) => (
    <div data-testid="projects-list" data-loading={String(isLoading)}>
      {pinnedProjectIds.join(',')}
    </div>
  ),
}))

vi.mock('../components/project/RepositoriesListView', () => ({ default: () => null }))
vi.mock('../components/project/GuidelinesView', () => ({ default: () => null }))
vi.mock('../components/project/CreateProjectDialog', () => ({ default: () => null }))
vi.mock('../components/project/CreateRepositoryDialog', () => ({ default: () => null }))
vi.mock('../components/project/LinkExternalRepositoryDialog', () => ({ default: () => null }))
vi.mock('../components/project/BrowseProvidersDialog', () => ({ default: () => null }))
vi.mock('../components/project/AgentSelectionModal', () => ({ default: () => null }))
vi.mock('../components/project/SampleProjectWizard', () => ({ default: () => null }))
vi.mock('../components/helix-org/HelixOrgTopNav', () => ({ default: () => null }))

describe('Projects pin loading', () => {
  it('keeps the project list loading until pinned project IDs resolve', () => {
    const queryClient = new QueryClient()
    const view = render(
      <QueryClientProvider client={queryClient}>
        <Projects />
      </QueryClientProvider>,
    )

    expect(screen.getByTestId('projects-list')).toHaveAttribute('data-loading', 'true')

    mocks.pinsLoading = false
    view.rerender(
      <QueryClientProvider client={queryClient}>
        <Projects />
      </QueryClientProvider>,
    )

    expect(screen.getByTestId('projects-list')).toHaveAttribute('data-loading', 'false')
    expect(screen.getByTestId('projects-list')).toHaveTextContent('project-pinned')
  })
})
