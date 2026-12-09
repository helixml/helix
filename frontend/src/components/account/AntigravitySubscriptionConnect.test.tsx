import { fireEvent, render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import AntigravitySubscriptionConnect from './AntigravitySubscriptionConnect'

const startLoginMutate = vi.fn()
const cancelLoginMutate = vi.fn()
const submitCodeMutate = vi.fn()
const deleteMutate = vi.fn()
let subscriptions: { id: string; owner_type: 'user' | 'org'; owner_id: string; status?: string }[] = []
let loginStatus: { found?: boolean; url?: string; error?: string } | undefined

vi.mock('../../services/antigravitySubscriptionsService', () => ({
  antigravitySubscriptionsQueryKey: ['antigravity-subscriptions'],
  useAntigravitySubscriptions: () => ({ data: subscriptions }),
  useDeleteAntigravitySubscription: () => ({ mutate: deleteMutate, isPending: false }),
  useStartAntigravityLogin: () => ({ mutate: startLoginMutate, isPending: false }),
  useCancelAntigravityLogin: () => ({ mutate: cancelLoginMutate, isPending: false }),
  useSubmitAntigravityLoginCode: () => ({ mutate: submitCodeMutate, isPending: false }),
  usePollAntigravityLogin: () => ({ data: loginStatus }),
}))

const SIGN_IN_URL = 'https://accounts.google.com/o/oauth2/v2/auth?client_id=x'

function renderConnect(props: { enableForOrgId?: string } = {}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const component = () => (
    <QueryClientProvider client={client}>
      <AntigravitySubscriptionConnect {...props} />
    </QueryClientProvider>
  )
  const result = render(component())
  return { ...result, rerenderConnect: () => result.rerender(component()) }
}

function startedLogin() {
  startLoginMutate.mockImplementation((_value, options) => options.onSuccess({ session_id: 'ses_login' }))
}

describe('AntigravitySubscriptionConnect', () => {
  beforeEach(() => {
    subscriptions = []
    loginStatus = undefined
    startLoginMutate.mockReset()
    cancelLoginMutate.mockReset()
    submitCodeMutate.mockReset()
    deleteMutate.mockReset()
  })

  it('starts a login and waits for the Google URL', () => {
    renderConnect({ enableForOrgId: 'org_1' })
    fireEvent.click(screen.getByRole('button', { name: 'Connect' }))

    expect(startLoginMutate).toHaveBeenCalledWith({ organization_id: 'org_1' }, expect.any(Object))
    expect(screen.getByText(/Starting a temporary headless sandbox/)).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Sign in with Google' })).not.toBeInTheDocument()
  })

  it('links to Google and submits the pasted code to the login session', () => {
    startedLogin()
    loginStatus = { found: false, url: SIGN_IN_URL }
    renderConnect()
    fireEvent.click(screen.getByRole('button', { name: 'Connect' }))

    expect(screen.getByRole('link', { name: 'Sign in with Google' })).toHaveAttribute('href', SIGN_IN_URL)
    const submit = screen.getByRole('button', { name: 'Submit code' })
    expect(submit).toBeDisabled()

    fireEvent.change(screen.getByLabelText('Authorization code'), { target: { value: '  4/0Abc-def  ' } })
    fireEvent.click(submit)

    expect(submitCodeMutate).toHaveBeenCalledWith(
      { sessionId: 'ses_login', code: '4/0Abc-def' },
      expect.any(Object),
    )
  })

  it('shows sign-in failures and lets the user start over', () => {
    startedLogin()
    loginStatus = { found: false, url: SIGN_IN_URL, error: 'Google sign-in failed: Malformed auth code' }
    renderConnect()
    fireEvent.click(screen.getByRole('button', { name: 'Connect' }))

    expect(screen.getByText('Google sign-in failed: Malformed auth code')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Submit code' })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }))

    expect(cancelLoginMutate).toHaveBeenCalledWith('ses_login')
    expect(startLoginMutate).toHaveBeenCalledTimes(2)
  })

  it('cancels the login desktop when the dialog closes', () => {
    startedLogin()
    loginStatus = { found: false, url: SIGN_IN_URL }
    renderConnect()
    fireEvent.click(screen.getByRole('button', { name: 'Connect' }))
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))

    expect(cancelLoginMutate).toHaveBeenCalledWith('ses_login')
  })

  it('reports success once the subscription is saved', () => {
    startedLogin()
    loginStatus = { found: false, url: SIGN_IN_URL }
    const { rerenderConnect } = renderConnect()
    fireEvent.click(screen.getByRole('button', { name: 'Connect' }))

    loginStatus = { found: true }
    subscriptions = [{ id: 'gsub_1', owner_type: 'user', owner_id: 'usr_1', status: 'active' }]
    rerenderConnect()

    expect(screen.getByText('Antigravity connected')).toBeInTheDocument()
  })

  it('disconnects an existing personal subscription', () => {
    subscriptions = [{ id: 'gsub_1', owner_type: 'user', owner_id: 'usr_1', status: 'active' }]
    renderConnect()
    fireEvent.click(screen.getByRole('button', { name: 'Disconnect' }))
    const dialog = screen.getByRole('dialog')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Disconnect' }))

    expect(deleteMutate).toHaveBeenCalledWith('gsub_1', expect.any(Object))
  })
})
