import { fireEvent, render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import AntigravitySubscriptionConnect from './AntigravitySubscriptionConnect'

const startLoginMutate = vi.fn()
const completeLoginMutate = vi.fn()
const deleteMutate = vi.fn()
let subscriptions: { id: string; owner_type: 'user' | 'org'; owner_id: string; status?: string }[] = []

vi.mock('../../services/antigravitySubscriptionsService', () => ({
  antigravitySubscriptionsQueryKey: ['antigravity-subscriptions'],
  useAntigravitySubscriptions: () => ({ data: subscriptions }),
  useDeleteAntigravitySubscription: () => ({ mutate: deleteMutate, isPending: false }),
  useStartAntigravityLogin: () => ({ mutate: startLoginMutate, isPending: false }),
  useCompleteAntigravityLogin: () => ({ mutate: completeLoginMutate, isPending: false }),
}))

const SIGN_IN_URL = 'https://accounts.google.com/o/oauth2/v2/auth?client_id=x&code_challenge=y'

function renderConnect(props: { enableForOrgId?: string } = {}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <AntigravitySubscriptionConnect {...props} />
    </QueryClientProvider>,
  )
}

function signInStarts() {
  startLoginMutate.mockImplementation((_value, options) => options.onSuccess({ login_id: 'sealed-login', url: SIGN_IN_URL }))
}

describe('AntigravitySubscriptionConnect', () => {
  beforeEach(() => {
    subscriptions = []
    startLoginMutate.mockReset()
    completeLoginMutate.mockReset()
    deleteMutate.mockReset()
  })

  it('starts a sign-in for the org being enabled', () => {
    renderConnect({ enableForOrgId: 'org_1' })
    fireEvent.click(screen.getByRole('button', { name: 'Connect' }))

    expect(startLoginMutate).toHaveBeenCalledWith({ organization_id: 'org_1' }, expect.any(Object))
    expect(screen.getByText('Preparing Google sign-in…')).toBeInTheDocument()
  })

  it('links to Google and completes the sign-in with the pasted code', () => {
    signInStarts()
    renderConnect()
    fireEvent.click(screen.getByRole('button', { name: 'Connect' }))

    expect(screen.getByRole('link', { name: 'Sign in with Google' })).toHaveAttribute('href', SIGN_IN_URL)
    const submit = screen.getByRole('button', { name: 'Submit code' })
    expect(submit).toBeDisabled()

    fireEvent.change(screen.getByLabelText('Authorization code'), { target: { value: '  4/0Abc-def  ' } })
    fireEvent.click(submit)

    expect(completeLoginMutate).toHaveBeenCalledWith(
      { login_id: 'sealed-login', code: '4/0Abc-def' },
      expect.any(Object),
    )
  })

  it('reports success once Google accepts the code', () => {
    signInStarts()
    completeLoginMutate.mockImplementation((_value, options) => options.onSuccess({ id: 'gsub_1' }))
    renderConnect()
    fireEvent.click(screen.getByRole('button', { name: 'Connect' }))
    fireEvent.change(screen.getByLabelText('Authorization code'), { target: { value: '4/0Abc' } })
    fireEvent.click(screen.getByRole('button', { name: 'Submit code' }))

    expect(screen.getByText('Antigravity connected')).toBeInTheDocument()
  })

  it('shows a rejected code and lets the user start over', () => {
    signInStarts()
    completeLoginMutate.mockImplementation((_value, options) => options.onError({
      response: { data: 'Google rejected the authorization code; start again and paste the newest code' },
    }))
    renderConnect()
    fireEvent.click(screen.getByRole('button', { name: 'Connect' }))
    fireEvent.change(screen.getByLabelText('Authorization code'), { target: { value: '4/0Abc' } })
    fireEvent.click(screen.getByRole('button', { name: 'Submit code' }))

    expect(screen.getByText(/Google rejected the authorization code/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Start over' }))
    expect(startLoginMutate).toHaveBeenCalledTimes(2)
  })

  it('disconnects an existing personal subscription', () => {
    subscriptions = [{ id: 'gsub_1', owner_type: 'user', owner_id: 'usr_1', status: 'active' }]
    renderConnect()
    fireEvent.click(screen.getByRole('button', { name: 'Disconnect' }))
    const dialog = screen.getByRole('dialog')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Disconnect' }))

    expect(deleteMutate).toHaveBeenCalledWith('gsub_1', expect.any(Object))
  })

  it('offers to reconnect when Google revoked the sign-in', () => {
    subscriptions = [{ id: 'gsub_1', owner_type: 'user', owner_id: 'usr_1', status: 'error' }]
    renderConnect()
    fireEvent.click(screen.getByRole('button', { name: 'Reconnect' }))

    expect(startLoginMutate).toHaveBeenCalledTimes(1)
  })

  it('does not offer to reconnect a working sign-in', () => {
    subscriptions = [{ id: 'gsub_1', owner_type: 'user', owner_id: 'usr_1', status: 'active' }]
    renderConnect()

    expect(screen.queryByRole('button', { name: 'Reconnect' })).not.toBeInTheDocument()
  })
})
