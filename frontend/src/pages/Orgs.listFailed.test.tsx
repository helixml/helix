import { fireEvent, render, screen } from '@testing-library/react'
import { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'

// A failed org list must not leave /orgs on a spinner with no way out.

const tools = vi.hoisted(() => ({
  organizations: [] as any[],
  listLoaded: false,
  listFailed: false,
  loadOrganizations: vi.fn(async () => {}),
}))

vi.mock('../hooks/useAccount', () => ({
  default: () => ({ user: { id: 'user-1' }, organizationTools: tools }),
}))
vi.mock('../components/system/Page', () => ({
  default: ({ children }: { children: ReactNode }) => <div>{children}</div>,
}))
vi.mock('../components/orgs/OrgsTable', () => ({
  default: ({ loading }: { loading: boolean }) => <div data-testid="orgs-table" data-loading={String(loading)} />,
}))
vi.mock('../components/orgs/EditOrgWindow', () => ({ default: () => null }))
vi.mock('../components/widgets/DeleteConfirmWindow', () => ({ default: () => null }))

import Orgs from './Orgs'

describe('Orgs page list states', () => {
  beforeEach(() => {
    tools.listLoaded = false
    tools.listFailed = false
    tools.loadOrganizations.mockClear()
  })

  it('shows loading while the list is in flight', () => {
    render(<Orgs />)
    expect(screen.getByTestId('orgs-table')).toHaveAttribute('data-loading', 'true')
  })

  it('shows an error with a retry when the list failed', () => {
    tools.listFailed = true
    render(<Orgs />)

    expect(screen.queryByTestId('orgs-table')).not.toBeInTheDocument()
    expect(screen.getByText("Couldn't load your organizations.")).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(tools.loadOrganizations).toHaveBeenCalledTimes(1)
  })
})
