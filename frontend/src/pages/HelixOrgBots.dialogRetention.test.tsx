import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { ReactNode } from 'react'
import { describe, expect, it, vi } from 'vitest'

const mocks = vi.hoisted(() => ({
  dialogOpen: vi.fn(),
}))

vi.mock('../components/helix-org/HelixOrgShell', () => ({
  default: ({ children }: { children: ReactNode }) => <>{children}</>,
}))
vi.mock('../components/helix-org/useHelixOrgBreadcrumbs', () => ({
  default: () => [],
}))
vi.mock('../components/helix-org/NewBotDialog', () => ({
  default: ({ open, onClose }: { open: boolean; onClose: () => void }) => {
    mocks.dialogOpen(open)
    return <button onClick={onClose}>Close bot dialog</button>
  },
}))
vi.mock('../hooks/useRouter', () => ({
  default: () => ({ params: { org_id: 'acme' }, navigate: vi.fn() }),
}))
vi.mock('../hooks/useSnackbar', () => ({
  default: () => ({ success: vi.fn(), error: vi.fn() }),
}))
vi.mock('../services/helixOrgService', () => ({
  useDeleteBot: () => ({ mutateAsync: vi.fn() }),
  useListHelixOrgBots: () => ({ data: [], isLoading: false }),
}))

import HelixOrgBots from './HelixOrgBots'

describe('HelixOrgBots dialog retention', () => {
  it('keeps the lazy dialog mounted while closing', async () => {
    render(<HelixOrgBots />)

    expect(mocks.dialogOpen).not.toHaveBeenCalled()
    fireEvent.click(screen.getAllByRole('button', { name: 'New Org Bot' })[0])

    await waitFor(() => expect(mocks.dialogOpen).toHaveBeenLastCalledWith(true))
    fireEvent.click(screen.getByRole('button', { name: 'Close bot dialog' }))

    await waitFor(() => expect(mocks.dialogOpen).toHaveBeenLastCalledWith(false))
    expect(screen.getByRole('button', { name: 'Close bot dialog' })).toBeInTheDocument()
  })
})
