import { render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import ClaudeSubscriptionConnect from './ClaudeSubscriptionConnect'

// Only an org owner may connect an org-level subscription. Eligibility is the
// caller's current role as reported by GET /organizations (`viewer_role`) —
// never the org's creator id and never a member roster.

const account = vi.hoisted(() => ({
  admin: false,
  organizations: [] as Array<Record<string, unknown>>,
}))

vi.mock('../../hooks/useApi', () => ({
  default: () => ({
    get: vi.fn(async () => []),
    post: vi.fn(async () => null),
    delete: vi.fn(async () => null),
    getApiClient: () => ({}),
  }),
}))

vi.mock('../../hooks/useSnackbar', () => ({
  default: () => ({ success: vi.fn(), error: vi.fn(), setSnackbar: vi.fn() }),
}))

vi.mock('../../hooks/useAccount', () => ({
  default: () => ({
    admin: account.admin,
    user: { id: 'usr_me' },
    organizationTools: { organizations: account.organizations },
  }),
}))

async function offersOrgOwnership() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={queryClient}>
      <ClaudeSubscriptionConnect variant="account" />
    </QueryClientProvider>,
  )
  await waitFor(() => expect(screen.getByText(/No Claude subscription connected/)).toBeInTheDocument())
  return screen.queryAllByText(/organization you own/).length > 0
}

describe('ClaudeSubscriptionConnect org owner eligibility', () => {
  beforeEach(() => {
    account.admin = false
    account.organizations = []
  })

  it('offers an org the caller currently owns', async () => {
    account.organizations = [{ id: 'org_a', name: 'a', owner: 'usr_other', member: true, viewer_role: 'owner' }]
    expect(await offersOrgOwnership()).toBe(true)
  })

  it('does not offer an org where the caller is a plain member', async () => {
    account.organizations = [{ id: 'org_a', name: 'a', owner: 'usr_other', member: true, viewer_role: 'member' }]
    expect(await offersOrgOwnership()).toBe(false)
  })

  it('does not offer an org the caller created but no longer owns', async () => {
    account.organizations = [{ id: 'org_a', name: 'a', owner: 'usr_me', member: true, viewer_role: 'member' }]
    expect(await offersOrgOwnership()).toBe(false)
  })

  it('does not offer an org to a non-admin listed without a role', async () => {
    account.organizations = [{ id: 'org_a', name: 'a', owner: 'usr_me', member: false }]
    expect(await offersOrgOwnership()).toBe(false)
  })

  // System admins act as owners of every org (server: AuthorizeOrgMember).
  it('offers any listed org to a system admin who is not a member', async () => {
    account.admin = true
    account.organizations = [{ id: 'org_a', name: 'a', owner: 'usr_other', member: false }]
    expect(await offersOrgOwnership()).toBe(true)
  })
})
