import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import ClaudeSubscriptionConnect from './ClaudeSubscriptionConnect'

const delegationUpdate = vi.fn()
const snackbarError = vi.fn()
const organizations = [{
  id: 'org_1',
  name: 'Hello',
  memberships: [{ user_id: 'usr_me', role: 'owner' }],
}]

vi.mock('../../hooks/useApi', () => ({
  default: () => ({
    get: vi.fn(async () => [{
      id: 'sub_1',
      owner_type: 'user',
      owner_id: 'usr_me',
      name: 'My Claude Subscription',
      status: 'active',
      credential_type: 'oauth',
      access_token_expires_at: new Date(Date.now() + 3600_000).toISOString(),
      delegated_org_ids: [],
    }]),
    getApiClient: () => ({
      v1ClaudeSubscriptionsDelegationUpdate: delegationUpdate,
    }),
  }),
}))

vi.mock('../../hooks/useSnackbar', () => ({
  default: () => ({ success: vi.fn(), error: snackbarError }),
}))

vi.mock('../../hooks/useAccount', () => ({
  default: () => ({
    admin: false,
    user: { id: 'usr_me' },
    organizationTools: { organizations },
  }),
}))

function renderAccount() {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  return render(
    <QueryClientProvider client={queryClient}>
      <ClaudeSubscriptionConnect variant="account" />
    </QueryClientProvider>,
  )
}

describe('ClaudeSubscriptionConnect delegation', () => {
  beforeEach(() => {
    delegationUpdate.mockReset()
    snackbarError.mockReset()
  })

  it('enables subscription mode when sharing succeeds', async () => {
    delegationUpdate.mockResolvedValue({ data: {} })
    renderAccount()

    fireEvent.click(await screen.findByRole('checkbox', { name: 'Hello' }))

    await waitFor(() => expect(delegationUpdate).toHaveBeenCalledWith('sub_1', {
      delegated_org_ids: ['org_1'],
      switch_to_subscription: undefined,
    }))
  })

  it('asks before replacing API-provider mode', async () => {
    delegationUpdate
      .mockRejectedValueOnce({ response: { status: 409, data: { message: 'organization org_1 is using API-provider mode' } } })
      .mockResolvedValueOnce({ data: {} })
    renderAccount()

    fireEvent.click(await screen.findByRole('checkbox', { name: 'Hello' }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText(/currently uses API providers/i)).toBeInTheDocument()

    fireEvent.click(within(dialog).getByRole('button', { name: 'Switch and share' }))
    await waitFor(() => expect(delegationUpdate).toHaveBeenLastCalledWith('sub_1', {
      delegated_org_ids: ['org_1'],
      switch_to_subscription: true,
    }))
  })

  it('offers to replace another member\'s delegation', async () => {
    delegationUpdate
      .mockRejectedValueOnce({
        response: { status: 409, data: { message: "Hello already uses Beatrice's Claude subscription. Replace it with yours, or ask Beatrice to remove that delegation." } },
      })
      .mockResolvedValueOnce({ data: {} })
    renderAccount()

    fireEvent.click(await screen.findByRole('checkbox', { name: 'Hello' }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText(/already uses Beatrice's Claude subscription/)).toBeInTheDocument()
    expect(within(dialog).queryByText(/API providers/)).not.toBeInTheDocument()

    fireEvent.click(within(dialog).getByRole('button', { name: 'Replace with mine' }))
    await waitFor(() => expect(delegationUpdate).toHaveBeenLastCalledWith('sub_1', {
      delegated_org_ids: ['org_1'],
      switch_to_subscription: undefined,
      replace_existing: true,
    }))
    expect(snackbarError).not.toHaveBeenCalled()
  })

  it('offers "Use mine instead" on an org that uses another member\'s subscription', async () => {
    delegationUpdate.mockResolvedValue({ data: {} })
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    })
    render(
      <QueryClientProvider client={queryClient}>
        <ClaudeSubscriptionConnect
          variant="button"
          enableForOrgId="org_1"
          orgSubscriptionOwner={{ id: 'usr_priya', name: 'Priya' }}
        />
      </QueryClientProvider>,
    )

    fireEvent.click(await screen.findByRole('button', { name: 'Use mine instead' }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText("Replace Priya's Claude subscription?")).toBeInTheDocument()

    fireEvent.click(within(dialog).getByRole('button', { name: 'Replace with mine' }))
    await waitFor(() => expect(delegationUpdate).toHaveBeenCalledWith('sub_1', {
      delegated_org_ids: ['org_1'],
      switch_to_subscription: undefined,
      replace_existing: true,
    }))
  })
})
