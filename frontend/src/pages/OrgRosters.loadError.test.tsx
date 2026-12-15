import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'

// Roster pages load their rosters on demand. A failed roster read must show
// an error with a retry, not a blank page. Real roster hooks, mocked client.

const mocks = vi.hoisted(() => ({
  membersDetail: vi.fn(),
  teamsDetail: vi.fn(),
  teamMembersDetail: vi.fn(),
  routerParams: {} as Record<string, string>,
}))

vi.mock('../hooks/useApi', () => ({
  default: () => ({
    getApiClient: () => ({
      v1OrganizationsMembersDetail: mocks.membersDetail,
      v1OrganizationsTeamsDetail: mocks.teamsDetail,
      v1OrganizationsTeamsMembersDetail: mocks.teamMembersDetail,
    }),
  }),
}))
vi.mock('../hooks/useAccount', () => ({
  default: () => ({
    user: { id: 'user-1' },
    admin: false,
    organizationTools: {
      orgID: 'my-org',
      organization: { id: 'org-1', name: 'my-org', member: true, viewer_role: 'owner' },
      organizations: [],
    },
  }),
}))
vi.mock('../hooks/useRouter', () => ({
  default: () => ({ name: 'org_people', params: mocks.routerParams, navigate: vi.fn() }),
}))
vi.mock('../hooks/useSnackbar', () => ({
  default: () => ({ success: vi.fn(), error: vi.fn(), info: vi.fn() }),
}))
vi.mock('../components/system/Page', () => ({
  default: ({ children }: { children: ReactNode }) => <div>{children}</div>,
}))
vi.mock('../components/orgs/MembersTable', () => ({
  default: ({ data }: { data: any[] }) => (
    <div data-testid="members">{data.map((member) => member.user_id).join(',')}</div>
  ),
}))
vi.mock('../components/orgs/TeamsTable', () => ({
  default: ({ data }: { data: any[] }) => <div data-testid="teams">{data.map((team) => team.name).join(',')}</div>,
}))
vi.mock('../components/orgs/UserSearchModal', () => ({ default: () => null }))
vi.mock('../components/orgs/EditTeamWindow', () => ({ default: () => null }))
vi.mock('../components/widgets/DeleteConfirmWindow', () => ({ default: () => null }))

import OrgPeople from './OrgPeople'
import OrgTeams from './OrgTeams'
import TeamPeople from './TeamPeople'

const renderPage = (page: ReactNode) => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(<QueryClientProvider client={queryClient}>{page}</QueryClientProvider>)
}

const serverError = () => Object.assign(new Error('Request failed with status code 500'), { response: { status: 500 } })

beforeEach(() => {
  vi.clearAllMocks()
  mocks.routerParams = { org_id: 'my-org' }
})

describe('roster load errors', () => {
  it('People shows a retry when the members read fails, and recovers', async () => {
    mocks.membersDetail
      .mockRejectedValueOnce(serverError())
      .mockResolvedValueOnce({ data: [{ user_id: 'usr-a', role: 'owner', user: { email: 'a@example.com' } }] })
    renderPage(<OrgPeople />)

    fireEvent.click(await screen.findByRole('button', { name: 'Retry' }))

    await waitFor(() => expect(screen.getByTestId('members')).toHaveTextContent('usr-a'))
    expect(screen.queryByRole('button', { name: 'Retry' })).not.toBeInTheDocument()
  })

  it('Teams shows a retry when the teams read fails, and recovers', async () => {
    mocks.teamsDetail
      .mockRejectedValueOnce(serverError())
      .mockResolvedValueOnce({ data: [{ id: 'team-1', name: 'Platform' }] })
    mocks.teamMembersDetail.mockResolvedValue({ data: [] })
    renderPage(<OrgTeams />)

    fireEvent.click(await screen.findByRole('button', { name: 'Retry' }))

    await waitFor(() => expect(screen.getByTestId('teams')).toHaveTextContent('Platform'))
  })

  it('Team people shows a retry when the teams read fails', async () => {
    mocks.routerParams = { org_id: 'my-org', team_id: 'team-1' }
    mocks.teamsDetail.mockRejectedValue(serverError())
    renderPage(<TeamPeople />)

    expect(await screen.findByText("Couldn't load this team.")).toBeInTheDocument()
    expect(screen.queryByText('No team members found')).not.toBeInTheDocument()
  })
})
