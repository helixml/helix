import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { ReactNode } from 'react'
import { describe, expect, it, vi } from 'vitest'

const mocks = vi.hoisted(() => ({
  createDialogOpen: vi.fn(),
}))

vi.mock('@tanstack/react-query', () => ({
  useQueryClient: () => ({ invalidateQueries: vi.fn() }),
}))
vi.mock('../components/system/Page', () => ({
  default: ({ children }: { children: ReactNode }) => <>{children}</>,
}))
vi.mock('../components/subscription/Paywall', () => ({
  default: ({ children }: { children: ReactNode }) => <>{children}</>,
}))
vi.mock('../components/helix-org/HelixOrgTopNav', () => ({ default: () => null }))
vi.mock('../components/project/ProjectsListView', () => ({
  default: ({ onCreateEmpty }: { onCreateEmpty: () => void }) => (
    <button onClick={onCreateEmpty}>Create empty project</button>
  ),
}))
vi.mock('../components/project/CreateProjectDialog', () => ({
  default: ({ open, onClose }: { open: boolean; onClose: () => void }) => {
    mocks.createDialogOpen(open)
    return <button onClick={onClose}>Close project dialog</button>
  },
}))
vi.mock('../hooks/useAccount', () => ({
  default: () => ({
    initialized: true,
    user: { id: 'user-1' },
    setShowLoginWindow: vi.fn(),
    orgNavigate: vi.fn(),
    organizationTools: { listLoaded: true, orgID: '' },
  }),
}))
vi.mock('../hooks/useRouter', () => ({
  default: () => ({ params: {}, removeParams: vi.fn() }),
}))
vi.mock('../hooks/useSnackbar', () => ({
  default: () => ({ success: vi.fn(), error: vi.fn(), info: vi.fn() }),
}))
vi.mock('../contexts/settingsDialog', () => ({
  useSettingsDialog: () => ({ openDialog: vi.fn() }),
}))
vi.mock('../hooks/useApi', () => ({ default: () => ({ getApiClient: vi.fn() }) }))
vi.mock('../hooks/useSubscriptionGate', () => ({
  default: () => ({ paywallActive: false, navigateToBilling: vi.fn() }),
}))
vi.mock('../services', () => ({
  useInstantiateSampleProject: () => ({ mutateAsync: vi.fn(), isPending: false }),
  useListProjects: () => ({ data: [], isLoading: false }),
  useListSampleProjects: () => ({ data: [] }),
  usePinProject: () => ({ mutate: vi.fn() }),
  usePinnedProjectIds: () => ({ data: [] }),
  useUnpinProject: () => ({ mutate: vi.fn() }),
}))
vi.mock('../services/gitRepositoryService', () => ({
  useGitRepositories: () => ({ data: [], isLoading: false }),
}))
vi.mock('../services/helixOrgService', () => ({
  useHelixOrgSettings: () => ({ data: undefined }),
}))

import Projects from './Projects'

describe('Projects dialog retention', () => {
  it('keeps the lazy create dialog mounted while closing', async () => {
    render(<Projects />)

    expect(mocks.createDialogOpen).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Create empty project' }))

    await waitFor(() => expect(mocks.createDialogOpen).toHaveBeenLastCalledWith(true))
    fireEvent.click(screen.getByRole('button', { name: 'Close project dialog' }))

    await waitFor(() => expect(mocks.createDialogOpen).toHaveBeenLastCalledWith(false))
    expect(screen.getByRole('button', { name: 'Close project dialog' })).toBeInTheDocument()
  })
})
