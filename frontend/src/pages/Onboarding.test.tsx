import { beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import Onboarding from './Onboarding'
import helixLogo from '../assets/helix-logo.webp'

const mockNavigateReplace = vi.fn()
const mockNavigate = vi.fn()
const mockSnackbarError = vi.fn()
const mockLoadOrganizations = vi.fn()
const mockV1UsersMeOnboardingCreate = vi.fn()
const mockV1OrgsSettingsUpdate = vi.fn()
const mockV1SubscriptionNewCreate = vi.fn()
const mockV1TopUpsNewCreate = vi.fn()
const mockRefetchWallet = vi.fn()
const mockUseGetWallet = vi.fn()
const mockCreateOrgMutateAsync = vi.fn()
const mockUpdateHarnesses = vi.fn()
const onboardingDraftKey = 'helix_onboarding_draft:v1:user-1'

const mockState = vi.hoisted(() => ({
  edition: 'cloud',
  billingEnabled: true,
  walletStatus: 'active',
  walletBalance: 42.5,
  providers: [] as any[],
  harnesses: [] as any[],
  onboardingHelixDefault: {
    provider: 'pe_helix',
    model: 'qwen3.8-flash-next',
    effort: 'high',
  },
  isLight: true,
}))

let mockAccountValue: any

function setAccountWithOrgs(orgs: Array<{
  id: string
  name: string
  display_name: string
  // `owner` is only the creator; the caller's own role is `viewer_role`.
  owner?: string
  member?: boolean
  viewer_role?: string
}>, userOverrides: Record<string, unknown> = {}) {
  mockAccountValue = {
    user: {
      id: 'user-1', name: 'Test User', email: 'test@example.com',
      ...userOverrides,
    },
    organizationTools: {
      organizations: orgs,
      organization: orgs[0],
      listLoaded: true,
      initialized: true,
      orgID: '',
      loadOrganizations: mockLoadOrganizations,
    },
    dismissOnboarding: vi.fn(),
    orgNavigate: vi.fn(),
  }
}

vi.mock('../hooks/useCodeAgentModelCatalogue', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../hooks/useCodeAgentModelCatalogue')>()
  const { testCodeAgentModels } = await import('../hooks/useCodeAgentModelCatalogue.fixture')
  const catalogue = actual.codeAgentModelCatalogue({ code_agent_models: testCodeAgentModels })
  return { ...actual, useCodeAgentModelCatalogue: () => catalogue }
})

vi.mock('../hooks/useAccount', () => ({
  default: () => mockAccountValue,
}))

vi.mock('../hooks/useApi', () => ({
  default: () => ({
    get: vi.fn(),
    getApiClient: () => ({
      v1UsersMeOnboardingCreate: mockV1UsersMeOnboardingCreate,
      v1OrgsSettingsUpdate: mockV1OrgsSettingsUpdate,
      v1SubscriptionNewCreate: mockV1SubscriptionNewCreate,
      v1TopUpsNewCreate: mockV1TopUpsNewCreate,
    }),
  }),
}))

vi.mock('../hooks/useSnackbar', () => ({
  default: () => ({
    error: mockSnackbarError,
    success: vi.fn(),
    info: vi.fn(),
  }),
}))

vi.mock('../hooks/useRouter', () => ({
  default: () => ({
    name: 'onboarding',
    params: {},
    meta: {},
    navigate: mockNavigate,
    navigateReplace: mockNavigateReplace,
    setParams: vi.fn(),
    mergeParams: vi.fn(),
    replaceParams: vi.fn(),
    removeParams: vi.fn(),
  }),
}))

vi.mock('../hooks/useLightTheme', () => ({
  default: () => ({ isLight: mockState.isLight }),
}))

vi.mock('../services/orgService', () => ({
  useCreateOrg: () => ({
    mutateAsync: mockCreateOrgMutateAsync,
    isPending: false,
  }),
}))

vi.mock('../services/userService', () => ({
  useGetConfig: () => ({
    data: {
      billing_enabled: mockState.billingEnabled,
      edition: mockState.edition,
      onboarding_helix_model_provider: mockState.onboardingHelixDefault.provider,
      onboarding_helix_model: mockState.onboardingHelixDefault.model,
      onboarding_helix_model_effort: mockState.onboardingHelixDefault.effort,
    },
    isLoading: false,
  }),
}))

vi.mock('../services/codeAgentHarnessesService', () => ({
  useUpdateOrgCodeAgentHarnesses: () => ({ mutateAsync: mockUpdateHarnesses }),
  useOrgCodeAgentHarnesses: () => ({
    data: mockState.harnesses,
    isLoading: false,
  }),
  findHarnessStatus: (harnesses: any[], runtime: string) =>
    harnesses.find((harness) => harness.runtime === runtime),
}))

vi.mock('../services/providersService', () => ({
  useListProviders: () => ({ data: mockState.providers, isLoading: false }),
}))

vi.mock('../services/useBilling', () => ({
  TOP_UP_AMOUNTS: [5, 10, 20, 50, 100],
  DEFAULT_TOP_UP_AMOUNT: 5,
  useGetWallet: (...args: unknown[]) => {
    mockUseGetWallet(...args)
    return {
      data: {
        subscription_status: mockState.walletStatus,
        subscription_created: 0,
        subscription_current_period_start: 0,
        subscription_current_period_end: 0,
        balance: mockState.walletBalance,
      },
      refetch: mockRefetchWallet,
      isFetching: false,
    }
  },
}))

vi.mock('../components/account/ClaudeSubscriptionConnect', () => ({
  default: ({ enableForOrgId }: { enableForOrgId?: string }) => (
    <button data-enable-for-org-id={enableForOrgId}>Connect Claude</button>
  ),
}))

vi.mock('../components/account/CodexSubscriptionConnect', () => ({
  default: ({ enableForOrgId }: { enableForOrgId?: string }) => (
    <button data-enable-for-org-id={enableForOrgId}>Connect ChatGPT</button>
  ),
}))

vi.mock('lucide-react', () => ({
  Bot: () => <span data-testid="bot-icon" />,
  Coins: () => <span data-testid="coins-icon" />,
}))

function renderOnboarding() {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })

  const tree = () => (
    <QueryClientProvider client={queryClient}>
      <Onboarding />
    </QueryClientProvider>
  )
  const view = render(tree())
  return { ...view, rerenderOnboarding: () => view.rerender(tree()) }
}

async function goToCodingAccessStep() {
  fireEvent.click(
    screen.getByRole('button', { name: /continue with this organization/i }),
  )

  if (mockState.billingEnabled) {
    await waitFor(() => {
      expect(screen.getByRole('button', { name: /^continue$/i })).toBeInTheDocument()
    })
    fireEvent.click(screen.getByRole('button', { name: /^continue$/i }))
  }

  await waitFor(() => {
    expect(screen.getByText('Choose how to run your agents')).toBeInTheDocument()
  })
}

describe('Onboarding', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    localStorage.clear()
    window.history.replaceState({}, '', '/onboarding')
    mockState.edition = 'cloud'
    mockState.billingEnabled = true
    mockState.walletStatus = 'active'
    mockState.walletBalance = 42.5
    mockState.isLight = true
    mockState.onboardingHelixDefault = {
      provider: 'pe_helix',
      model: 'qwen3.8-flash-next',
      effort: 'high',
    }
    mockState.providers = [{
      id: 'pe_helix',
      name: 'helix',
      status: 'ok',
      available_models: [{
        id: 'qwen3.8-flash-next',
        model_info: { name: 'Qwen: Qwen3.8 Flash Next' },
        enabled: true,
        type: 'chat',
      }],
    }]
    mockState.harnesses = [
      { runtime: 'zed_agent', enabled: true, subscription_enabled: false },
      { runtime: 'claude_code', enabled: false, subscription_enabled: false, viewer_has_subscription: true },
      { runtime: 'codex_cli', enabled: false, subscription_enabled: false, viewer_has_subscription: false },
    ]
    mockV1UsersMeOnboardingCreate.mockResolvedValue({})
    mockV1OrgsSettingsUpdate.mockResolvedValue({})
    mockV1SubscriptionNewCreate.mockResolvedValue({})
    mockV1TopUpsNewCreate.mockResolvedValue({})
    mockCreateOrgMutateAsync.mockResolvedValue(undefined)
    mockUpdateHarnesses.mockResolvedValue([])
    // Like the real list refetch after creating an org: the new org comes back
    // with the creator's current role, which the server reports as owner.
    mockLoadOrganizations.mockImplementation(async () => {
      const created = await mockCreateOrgMutateAsync.mock.results.at(-1)?.value
      if (!created?.id) return
      const orgs = mockAccountValue.organizationTools.organizations
      if (orgs.some((org: { id: string }) => org.id === created.id)) return
      setAccountWithOrgs([...orgs, { ...created, member: true, viewer_role: 'owner' }])
    })
    setAccountWithOrgs([
      { id: 'org-1', name: 'my-org', display_name: 'My Org', owner: 'user-1', member: true, viewer_role: 'owner' },
    ])
  })

  it('greets the user by their full name', () => {
    renderOnboarding()

    expect(screen.getByText('Hello, Test User')).toBeInTheDocument()
    expect(screen.getByText("Let's set you up for success 😉")).toBeInTheDocument()
  })

  it('ends after coding access and defaults to Helix credits', async () => {
    renderOnboarding()
    await goToCodingAccessStep()

    expect(screen.getByText('Helix needs an LLM to run your agents.')).toBeVisible()
    expect(screen.getByText(
      'Choose how to power your AI agents: use Helix credits, or connect your Claude or ChatGPT subscription.',
    )).toBeVisible()
    expect(screen.getByRole('button', { name: 'Launch Helix' })).toBeEnabled()
    const helix = screen.getByRole('button', { name: /helix models/i })
    expect(helix).toBeInTheDocument()
    expect(within(helix).getByText('Use a Helix model. Add credits to get started.')).toBeVisible()
    expect(helix.querySelector(`img[src="${helixLogo}"]`)).toHaveAttribute('alt', '')
    expect(screen.getByRole('button', { name: /claude subscription/i })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /chatgpt subscription/i })).toBeInTheDocument()
    const balance = screen.getByRole('group', { name: 'Helix credit balance' })
    expect(within(balance).getByText('42.50 Helix credits')).toBeVisible()
    expect(within(balance).queryByText(/pay for AI model usage/)).not.toBeInTheDocument()
    expect(screen.queryByText(/Recommended model:/)).not.toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Meet your Chief of Staff' })).not.toBeInTheDocument()
    expect(screen.queryByText(/Qwen: Qwen3.8 Flash Next/)).not.toBeInTheDocument()
    expect(screen.queryByLabelText('Helix provider')).not.toBeInTheDocument()
    expect(screen.queryByText(/create your first project/i)).not.toBeInTheDocument()
    expect(screen.queryByText(/create your first task/i)).not.toBeInTheDocument()
    expect(screen.queryByText(/where is your code/i)).not.toBeInTheDocument()
  })

  it('shows provider cards as selectable actions without a dismiss control', async () => {
    renderOnboarding()

    expect(screen.queryByTestId('CloseIcon')).not.toBeInTheDocument()
    await goToCodingAccessStep()

    const helix = screen.getByRole('button', { name: /helix models/i })
    const claude = screen.getByRole('button', { name: /claude subscription/i })
    const codex = screen.getByRole('button', { name: /chatgpt subscription/i })

    expect(helix).toHaveAttribute('aria-pressed', 'true')
    expect(claude).toHaveAttribute('aria-pressed', 'false')
    expect(codex).toHaveAttribute('aria-pressed', 'false')
    expect(within(helix).getByText('Selected')).toHaveStyle({ color: '#1a1a2e' })
    expect(within(claude).getByText('Connected')).toHaveStyle({ color: '#1a1a2e' })
    expect(within(claude).getByText('Select')).toBeVisible()
    expect(within(codex).getByText('Select')).toBeVisible()

    fireEvent.click(claude)

    expect(helix).toHaveAttribute('aria-pressed', 'false')
    expect(claude).toHaveAttribute('aria-pressed', 'true')
    expect(within(helix).getByText('Select')).toBeVisible()
    expect(within(claude).getByText('Selected')).toBeVisible()
  })

  it('saves the selected Helix runtime and opens the Chief of Staff on cloud', async () => {
    renderOnboarding()
    await goToCodingAccessStep()

    await waitFor(() => expect(localStorage.getItem(onboardingDraftKey)).not.toBeNull())

    await act(async () => {
      fireEvent.click(
        screen.getByRole('button', { name: 'Launch Helix' }),
      )
    })

    await waitFor(() => {
      expect(mockV1UsersMeOnboardingCreate).toHaveBeenCalledTimes(1)
    })
    expect(mockAccountValue.dismissOnboarding).toHaveBeenCalledTimes(1)
    expect(mockV1OrgsSettingsUpdate).toHaveBeenCalledWith('agent.default', 'my-org', {
      value: JSON.stringify({
        code_agent_runtime: 'zed_agent',
        code_agent_credential_type: 'api_key',
        provider: 'pe_helix',
        model: 'qwen3.8-flash-next',
        reasoning_effort: 'high',
      }),
    })
    expect(localStorage.getItem('selected_org')).toBe('my-org')
    expect(localStorage.getItem(onboardingDraftKey)).toBeNull()
    expect(mockNavigateReplace).toHaveBeenCalledWith('org_bot_session', {
      org_id: 'my-org',
      bot_id: 'chief-of-staff',
      intro: '1',
    })
    expect(mockUpdateHarnesses).not.toHaveBeenCalled()
  })

  it('restores onboarding progress and choices after remounting', async () => {
    const firstRender = renderOnboarding()
    await goToCodingAccessStep()

    fireEvent.click(screen.getByRole('button', { name: /claude subscription/i }))
    fireEvent.mouseDown(screen.getByLabelText('Claude model'))
    fireEvent.click(screen.getByRole('option', { name: /Claude Fable 5/i }))

    await waitFor(() => {
      expect(JSON.parse(localStorage.getItem(onboardingDraftKey) || '{}')).toMatchObject({
        activeStepType: 'provider',
        completedStepTypes: ['signin', 'organization', 'subscription'],
        createdOrgId: 'org-1',
        codingAccessOption: 'claude',
        claudeModel: 'claude-fable-5',
      })
    })
    firstRender.unmount()

    renderOnboarding()

    await screen.findByText('Choose how to run your agents')
    expect(screen.getByRole('button', { name: /claude subscription/i })).toHaveAttribute(
      'aria-pressed',
      'true',
    )
    expect(screen.getByLabelText('Claude model')).toHaveTextContent('Claude Fable 5')
  })

  it('requires a Claude connection only when Claude is selected', async () => {
    mockState.harnesses = mockState.harnesses.map((harness) =>
      harness.runtime === 'claude_code'
        ? { ...harness, viewer_has_subscription: false }
        : harness)
    renderOnboarding()
    await goToCodingAccessStep()

    fireEvent.click(screen.getByRole('button', { name: /claude subscription/i }))

    expect(screen.getByRole('button', { name: 'Connect Claude' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Launch Helix' })).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Connect Claude' })).toHaveAttribute(
      'data-enable-for-org-id',
      'org-1',
    )
  })

  it('requires a ChatGPT connection only when ChatGPT is selected', async () => {
    renderOnboarding()
    await goToCodingAccessStep()

    fireEvent.click(screen.getByRole('button', { name: /chatgpt subscription/i }))

    expect(screen.getByRole('button', { name: 'Connect ChatGPT' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Launch Helix' })).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Connect ChatGPT' })).toHaveAttribute(
      'data-enable-for-org-id',
      'org-1',
    )
  })

  it('selects a Codex subscription model and enables only that harness', async () => {
    mockState.harnesses = mockState.harnesses.map((harness) =>
      harness.runtime === 'codex_cli'
        ? { ...harness, viewer_has_subscription: true }
        : harness)
    renderOnboarding()
    await goToCodingAccessStep()

    fireEvent.click(screen.getByRole('button', { name: /chatgpt subscription/i }))
    fireEvent.mouseDown(screen.getByLabelText('Codex model'))
    fireEvent.click(screen.getByRole('option', { name: 'GPT-5.6 Terra' }))
    const continueButton = screen.getByRole('button', {
      name: 'Launch Helix',
    })
    expect(continueButton).toBeEnabled()

    await act(async () => {
      fireEvent.click(continueButton)
    })

    await waitFor(() => {
      expect(mockNavigateReplace).toHaveBeenCalledWith('org_bot_session', {
        org_id: 'my-org',
        bot_id: 'chief-of-staff',
        intro: '1',
      })
    })
    expect(mockUpdateHarnesses).toHaveBeenCalledWith([{
      runtime: 'codex_cli',
      enabled: true,
      subscription_enabled: true,
    }])
    expect(mockV1OrgsSettingsUpdate).toHaveBeenCalledWith('agent.default', 'my-org', {
      value: JSON.stringify({
        code_agent_runtime: 'codex_cli',
        code_agent_credential_type: 'subscription',
        provider: '',
        model: 'gpt-5.6-terra',
        reasoning_effort: 'none',
      }),
    })
  })

  it('keeps project creation for an existing self-hosted organization', async () => {
    mockState.edition = 'self-hosted'
    renderOnboarding()
    await goToCodingAccessStep()

    fireEvent.click(screen.getByRole('button', { name: /claude subscription/i }))
    fireEvent.mouseDown(screen.getByLabelText('Claude model'))
    fireEvent.click(screen.getByRole('option', { name: /Claude Fable 5/i }))
    fireEvent.click(screen.getByRole('button', { name: /continue with claude subscription/i }))

    await waitFor(() => expect(mockNavigateReplace).toHaveBeenCalledWith('org_projects', {
      org_id: 'my-org',
      create_project_config: JSON.stringify({
        runtime: 'claude_code',
        credential_type: 'subscription',
        model: 'claude-fable-5',
      }),
    }))
    expect(mockUpdateHarnesses).toHaveBeenCalledWith([{
      runtime: 'claude_code',
      enabled: true,
      subscription_enabled: true,
    }])
    expect(mockV1OrgsSettingsUpdate).toHaveBeenCalledWith('agent.default', 'my-org', {
      value: JSON.stringify({
        code_agent_runtime: 'claude_code',
        code_agent_credential_type: 'subscription',
        provider: '',
        model: 'claude-fable-5',
        reasoning_effort: 'none',
      }),
    })
  })

  it('blocks Helix completion when no allowed provider is available', async () => {
    mockState.providers = []
    renderOnboarding()
    await goToCodingAccessStep()

    expect(screen.queryByRole('button', { name: 'Launch Helix' })).not.toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Meet your Chief of Staff' })).not.toBeInTheDocument()
    expect(screen.getByText(/selected Helix model is not available/)).toBeVisible()
  })

  it('offers credits and provider connections instead of Chief of Staff when balance is zero', async () => {
    mockState.walletBalance = 0
    mockState.harnesses = mockState.harnesses.map((harness) => ({
      ...harness,
      viewer_has_subscription: false,
    }))
    renderOnboarding()
    await goToCodingAccessStep()

    expect(screen.queryByRole('button', { name: 'Launch Helix' })).not.toBeInTheDocument()
    const balance = screen.getByRole('group', { name: 'Helix credit balance' })
    expect(within(balance).getByText('0.00 Helix credits')).toHaveStyle({ color: '#c2410c' })
    expect(within(balance).getByTestId('coins-icon')).toBeVisible()
    expect(within(balance).getByTestId('coins-icon').parentElement).toHaveStyle({ color: '#c2410c' })
    expect(screen.getByRole('button', { name: 'Add credits' })).toBeEnabled()
    expect(screen.getByRole('combobox', { name: 'Top-up amount' })).toHaveTextContent('$5')
    expect(screen.getByRole('button', { name: /claude subscription/i })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /chatgpt subscription/i })).toBeInTheDocument()

    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Add credits' }))
    })
    expect(mockV1TopUpsNewCreate).toHaveBeenCalledWith({
      amount: 5,
      org_id: 'org-1',
      return_url: '/onboarding?org_id=org-1&step=provider',
    })
    expect(mockNavigate).not.toHaveBeenCalled()
  })

  it('retains accent labels in dark mode', async () => {
    mockState.isLight = false
    renderOnboarding()
    await goToCodingAccessStep()

    const helix = screen.getByRole('button', { name: /helix models/i })
    const claude = screen.getByRole('button', { name: /claude subscription/i })
    expect(within(helix).getByText('Selected')).toHaveStyle({ color: '#00e891' })
    expect(within(claude).getByText('Connected')).toHaveStyle({ color: '#00e891' })
  })

  it('preserves newly-created organization context through top-up checkout', async () => {
    mockState.walletBalance = 0
    setAccountWithOrgs([])
    mockCreateOrgMutateAsync.mockResolvedValue({
      id: 'org-2',
      name: 'new-org',
      display_name: 'New Org',
    })
    renderOnboarding()

    fireEvent.change(screen.getByLabelText('Organization name'), {
      target: { value: 'New Org' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Create organization' }))
    await waitFor(() => expect(screen.getByRole('button', { name: /^continue$/i })).toBeEnabled())
    fireEvent.click(screen.getByRole('button', { name: /^continue$/i }))
    fireEvent.mouseDown(await screen.findByRole('combobox', { name: 'Top-up amount' }))
    expect(screen.getAllByRole('option').map((option) => option.textContent)).toEqual([
      '$5',
      '$10',
      '$20',
      '$50',
      '$100',
    ])
    fireEvent.click(screen.getByRole('option', { name: '$100' }))
    await act(async () => {
      fireEvent.click(await screen.findByRole('button', { name: 'Add credits' }))
    })

    expect(mockV1TopUpsNewCreate).toHaveBeenCalledWith({
      amount: 100,
      org_id: 'org-2',
      return_url: '/onboarding?org_id=org-2&step=provider&created_org=true',
    })
  })

  it('defaults a connected Claude model so onboarding can finish', async () => {
    mockState.walletBalance = 0
    renderOnboarding()
    await goToCodingAccessStep()

    fireEvent.click(screen.getByRole('button', { name: /claude subscription/i }))
    const button = await screen.findByRole('button', { name: 'Launch Helix' })
    fireEvent.click(button)

    await waitFor(() => expect(mockV1OrgsSettingsUpdate).toHaveBeenCalledWith(
      'agent.default',
      'my-org',
      { value: JSON.stringify({
        code_agent_runtime: 'claude_code',
        code_agent_credential_type: 'subscription',
        provider: '',
        model: 'claude-opus-5-5',
        reasoning_effort: 'none',
      }) },
    ))
  })

  it('defaults a connected ChatGPT model so onboarding can finish', async () => {
    mockState.harnesses = mockState.harnesses.map((harness) =>
      harness.runtime === 'codex_cli'
        ? { ...harness, viewer_has_subscription: true }
        : harness)
    renderOnboarding()
    await goToCodingAccessStep()

    fireEvent.click(screen.getByRole('button', { name: /chatgpt subscription/i }))
    const button = await screen.findByRole('button', { name: 'Launch Helix' })
    fireEvent.click(button)

    await waitFor(() => expect(mockV1OrgsSettingsUpdate).toHaveBeenCalledWith(
      'agent.default',
      'my-org',
      { value: JSON.stringify({
        code_agent_runtime: 'codex_cli',
        code_agent_credential_type: 'subscription',
        provider: '',
        model: 'gpt-6-sol',
        reasoning_effort: 'none',
      }) },
    ))
  })

  it('restores the provider step after a successful top-up', async () => {
    window.history.replaceState(
      {},
      '',
      '/onboarding?org_id=org-1&step=provider&created_org=true&success=true&session_id=cs_1',
    )
    renderOnboarding()

    await screen.findByText('Choose how to run your agents')
    expect(screen.getByRole('button', { name: 'Launch Helix' })).toBeEnabled()
    expect(mockRefetchWallet).toHaveBeenCalled()
    expect(window.location.search).toBe('?org_id=org-1&step=provider&created_org=true')
  })

  it('shows confirmation and refreshes the wallet after returning from subscription checkout', async () => {
    mockState.walletStatus = 'not_subscribed'
    setAccountWithOrgs([
      { id: 'org-1', name: 'my-org', display_name: 'My Org', owner: 'user-1', member: true, viewer_role: 'owner' },
    ])
    window.history.replaceState(
      {},
      '',
      '/onboarding?org_id=org-1&success=true&session_id=cs_1',
    )

    renderOnboarding()

    expect(await screen.findByText('Confirming your free trial with Stripe...')).toBeInTheDocument()
    expect(mockUseGetWallet).toHaveBeenCalledWith('org-1', true, true)
    await waitFor(() => expect(mockRefetchWallet).toHaveBeenCalled())
  })

  it('never offers a second trial after successful checkout confirmation times out', async () => {
    mockState.walletStatus = 'not_subscribed'
    window.history.replaceState(
      {},
      '',
      '/onboarding?org_id=org-1&success=true&session_id=cs_slow_webhook',
    )
    let refresh: (() => Promise<void>) | undefined
    const intervalSpy = vi.spyOn(window, 'setInterval').mockImplementation((function mockInterval(callback: TimerHandler) {
      refresh = callback as () => Promise<void>
      return 1
    }) as typeof window.setInterval)

    renderOnboarding()
    expect(await screen.findByText('Confirming your free trial with Stripe...')).toBeInTheDocument()
    expect(refresh).toBeDefined()
    for (let attempt = 0; attempt < 15; attempt += 1) {
      await act(async () => refresh?.())
    }

    expect(screen.getByRole('button', { name: /confirming your trial/i })).toBeDisabled()
    expect(screen.queryByRole('button', { name: /start 72-hour free trial/i })).not.toBeInTheDocument()
    intervalSpy.mockRestore()
  })

  it('requires a non-owner to ask the owner before changing subscription policy', async () => {
    setAccountWithOrgs([
      { id: 'org-1', name: 'my-org', display_name: 'My Org', owner: 'another-user', member: true, viewer_role: 'member' },
    ])
    renderOnboarding()
    await goToCodingAccessStep()

    fireEvent.click(screen.getByRole('button', { name: /claude subscription/i }))
    fireEvent.mouseDown(screen.getByLabelText('Claude model'))
    fireEvent.click(screen.getByRole('option', { name: /Claude Fable 5/i }))

    expect(screen.getByText(
      'Ask an organization owner to set the Default Runtime.',
    )).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Launch Helix' })).toBeDisabled()
    expect(mockUpdateHarnesses).not.toHaveBeenCalled()
  })

  // Ownership is the caller's current role from the org list. Being the org's
  // creator (`owner`) is not ownership, and neither is a membership the admin
  // doesn't have.
  it.each([
    ['a former owner who still created the org', { owner: 'user-1', member: true, viewer_role: 'member' }],
    ['an admin who is not a member', { owner: 'another-user', member: false }],
  ])('treats %s as a non-owner', async (_label, caller) => {
    setAccountWithOrgs([
      { id: 'org-1', name: 'my-org', display_name: 'My Org', ...caller },
    ])
    renderOnboarding()
    await goToCodingAccessStep()

    fireEvent.click(screen.getByRole('button', { name: /claude subscription/i }))
    fireEvent.mouseDown(screen.getByLabelText('Claude model'))
    fireEvent.click(screen.getByRole('option', { name: /Claude Fable 5/i }))

    expect(screen.getByText(
      'Ask an organization owner to set the Default Runtime.',
    )).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Launch Helix' })).toBeDisabled()
  })

  it('does not trust an ownership flag saved in a restored draft', async () => {
    setAccountWithOrgs([
      { id: 'org-1', name: 'my-org', display_name: 'My Org', owner: 'user-1', member: true, viewer_role: 'member' },
    ])
    localStorage.setItem(onboardingDraftKey, JSON.stringify({
      activeStepType: 'provider',
      completedStepTypes: ['signin', 'organization', 'subscription'],
      orgMode: 'select',
      selectedOrgId: 'org-1',
      orgDisplayName: '',
      createdOrgId: 'org-1',
      createdOrgDuringOnboarding: false,
      codingAccessOption: 'helix',
      // Written by an older build; must be ignored.
      createdOrg: { id: 'org-1', viewer_is_owner: true },
      viewer_is_owner: true,
    }))
    renderOnboarding()

    await waitFor(() => {
      expect(screen.getByText(
        'Ask an organization owner to set the Default Runtime.',
      )).toBeInTheDocument()
    })
    expect(screen.getByRole('button', { name: 'Launch Helix' })).toBeDisabled()
  })

  it('waits for a successful org list before restoring a draft', async () => {
    setAccountWithOrgs([
      { id: 'org-1', name: 'my-org', display_name: 'My Org', owner: 'user-1', member: true, viewer_role: 'owner' },
    ])
    mockAccountValue.organizationTools.listLoaded = false
    mockAccountValue.organizationTools.organizations = []
    localStorage.setItem(onboardingDraftKey, JSON.stringify({
      activeStepType: 'provider',
      completedStepTypes: ['signin', 'organization', 'subscription'],
      orgMode: 'select',
      selectedOrgId: 'org-1',
      orgDisplayName: '',
      createdOrgId: 'org-1',
      createdOrgDuringOnboarding: false,
      codingAccessOption: 'helix',
    }))
    const view = renderOnboarding()
    expect(screen.queryByRole('button', { name: 'Launch Helix' })).not.toBeInTheDocument()

    setAccountWithOrgs([
      { id: 'org-1', name: 'my-org', display_name: 'My Org', owner: 'user-1', member: true, viewer_role: 'owner' },
    ])
    view.rerenderOnboarding()

    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'Launch Helix' })).toBeEnabled()
    })
  })

  it('offers a retry instead of creating an org or dropping the draft when the org list fails', async () => {
    setAccountWithOrgs([])
    mockAccountValue.organizationTools.listLoaded = false
    mockAccountValue.organizationTools.listFailed = true
    const draft = JSON.stringify({
      activeStepType: 'provider',
      completedStepTypes: ['signin', 'organization', 'subscription'],
      orgMode: 'select',
      selectedOrgId: 'org-1',
      orgDisplayName: '',
      createdOrgId: 'org-1',
      createdOrgDuringOnboarding: false,
      codingAccessOption: 'helix',
    })
    localStorage.setItem(onboardingDraftKey, draft)
    const view = renderOnboarding()

    expect(await screen.findByText("Couldn't load your organizations.")).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /create/i })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(mockLoadOrganizations).toHaveBeenCalled()
    expect(mockCreateOrgMutateAsync).not.toHaveBeenCalled()
    expect(localStorage.getItem(onboardingDraftKey)).toBe(draft)

    setAccountWithOrgs([
      { id: 'org-1', name: 'my-org', display_name: 'My Org', owner: 'user-1', member: true, viewer_role: 'owner' },
    ])
    view.rerenderOnboarding()

    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'Launch Helix' })).toBeEnabled()
    })
    expect(mockCreateOrgMutateAsync).not.toHaveBeenCalled()
  })

  it('resolves create to an org the caller owns now, not one they merely created', async () => {
    mockState.walletStatus = 'not_subscribed'
    setAccountWithOrgs([
      { id: 'org-1', name: 'my-org', display_name: 'My Org', owner: 'user-1', member: true, viewer_role: 'member' },
      { id: 'org-3', name: 'owned-org', display_name: 'Owned Org', owner: 'another-user', member: true, viewer_role: 'owner' },
    ])
    localStorage.setItem(onboardingDraftKey, JSON.stringify({
      activeStepType: 'organization',
      completedStepTypes: ['signin'],
      orgMode: 'create',
      selectedOrgId: '',
      orgDisplayName: 'My Org',
      createdOrgId: '',
      createdOrgDuringOnboarding: true,
    }))
    renderOnboarding()

    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'Create organization' })).toBeEnabled()
    })
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Create organization' }))
    })

    expect(mockCreateOrgMutateAsync).not.toHaveBeenCalled()
    await waitFor(() => {
      expect(screen.getByText('Selected organization: Owned Org')).toBeInTheDocument()
    })
  })

  it('does not rewrite policy when subscription access is already enabled', async () => {
    mockState.harnesses = mockState.harnesses.map((harness) =>
      harness.runtime === 'claude_code'
        ? { ...harness, enabled: true, subscription_enabled: true }
        : harness)
    renderOnboarding()
    await goToCodingAccessStep()

    fireEvent.click(screen.getByRole('button', { name: /claude subscription/i }))
    fireEvent.mouseDown(screen.getByLabelText('Claude model'))
    fireEvent.click(screen.getByRole('option', { name: /Claude Fable 5/i }))
    fireEvent.click(screen.getByRole('button', { name: 'Launch Helix' }))

    await waitFor(() => expect(mockNavigateReplace).toHaveBeenCalledWith(
      'org_bot_session',
      { org_id: 'my-org', bot_id: 'chief-of-staff', intro: '1' },
    ))
    expect(mockUpdateHarnesses).not.toHaveBeenCalled()
  })

  it('opens the Chief of Staff for an organization created during self-hosted onboarding', async () => {
    mockState.edition = 'self-hosted'
    mockState.billingEnabled = false
    setAccountWithOrgs([])
    mockCreateOrgMutateAsync.mockResolvedValue({
      id: 'org-2',
      name: 'new-org',
      display_name: 'New Org',
    })
    renderOnboarding()

    fireEvent.change(screen.getByLabelText('Organization name'), {
      target: { value: 'New Org' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Create organization' }))

    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'Launch Helix' })).toBeEnabled()
    })
    fireEvent.click(screen.getByRole('button', { name: 'Launch Helix' }))

    await waitFor(() => expect(mockNavigateReplace).toHaveBeenCalledWith(
      'org_bot_session',
      { org_id: 'new-org', bot_id: 'chief-of-staff', intro: '1' },
    ))
  })

  it('pins the created organization id into the URL so it survives refresh without a draft', async () => {
    mockState.walletStatus = 'not_subscribed'
    setAccountWithOrgs([])
    mockCreateOrgMutateAsync.mockResolvedValue({
      id: 'org-2',
      name: 'new-org',
      display_name: 'New Org',
    })
    const firstRender = renderOnboarding()

    fireEvent.change(screen.getByLabelText('Organization name'), {
      target: { value: 'New Org' },
    })
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Create organization' }))
    })
    expect(window.location.search).toBe('?org_id=org-2&created_org=true')
    firstRender.unmount()

    // Refresh loses the localStorage draft; the URL must still restore the
    // canonical organization instead of offering to create another one.
    setAccountWithOrgs([
      { id: 'org-2', name: 'new-org', display_name: 'New Org', owner: 'user-1', member: true, viewer_role: 'owner' },
    ])
    localStorage.clear()
    renderOnboarding()

    await waitFor(() => {
      expect(screen.getByText('Selected organization: New Org')).toBeInTheDocument()
    })
    expect(mockCreateOrgMutateAsync).toHaveBeenCalledTimes(1)
    expect(screen.queryByRole('button', { name: 'Create organization' })).not.toBeInTheDocument()
    expect(mockV1TopUpsNewCreate).not.toHaveBeenCalled()
  })

  it('resolves create to the owned organization instead of a duplicate when round-trip state was lost', async () => {
    mockState.walletStatus = 'not_subscribed'
    localStorage.setItem(onboardingDraftKey, JSON.stringify({
      activeStepType: 'organization',
      completedStepTypes: ['signin'],
      orgMode: 'create',
      selectedOrgId: '',
      orgDisplayName: 'My Org',
      createdOrgId: '',
      createdOrgDuringOnboarding: true,
    }))
    renderOnboarding()

    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'Create organization' })).toBeEnabled()
    })
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Create organization' }))
    })

    expect(mockCreateOrgMutateAsync).not.toHaveBeenCalled()
    await waitFor(() => {
      expect(screen.getByText('Selected organization: My Org')).toBeInTheDocument()
    })
    await waitFor(() => {
      expect(screen.getByRole('button', { name: /start 72-hour free trial/i })).toBeEnabled()
    })
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /start 72-hour free trial/i }))
    })
    expect(mockV1SubscriptionNewCreate).toHaveBeenCalledWith({
      org_id: 'org-1',
      return_url: '/onboarding?org_id=org-1',
    })
  })

  it('restores a new self-hosted organization after Stripe returns', async () => {
    mockState.edition = 'self-hosted'
    mockState.walletStatus = 'not_subscribed'
    setAccountWithOrgs([])
    mockCreateOrgMutateAsync.mockResolvedValue({
      id: 'org-2',
      name: 'new-org',
      display_name: 'New Org',
    })
    const firstRender = renderOnboarding()

    fireEvent.change(screen.getByLabelText('Organization name'), {
      target: { value: 'New Org' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Create organization' }))
    await waitFor(() => {
      expect(screen.getByRole('button', { name: /start 72-hour free trial/i })).toBeEnabled()
    })
    fireEvent.click(screen.getByRole('button', { name: /start 72-hour free trial/i }))

    await waitFor(() => expect(mockV1SubscriptionNewCreate).toHaveBeenCalledWith({
      org_id: 'org-2',
      return_url: '/onboarding?org_id=org-2&created_org=true',
    }))
    firstRender.unmount()

    mockState.walletStatus = 'active'
    setAccountWithOrgs([
      { id: 'org-2', name: 'new-org', display_name: 'New Org', owner: 'user-1', member: true, viewer_role: 'owner' },
    ])
    window.history.replaceState(
      {},
      '',
      '/onboarding?org_id=org-2&created_org=true&success=true',
    )
    renderOnboarding()

    await waitFor(() => {
      expect(screen.getByRole('button', { name: /^continue$/i })).toBeEnabled()
    })
    fireEvent.click(screen.getByRole('button', { name: /^continue$/i }))
    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'Launch Helix' })).toBeEnabled()
    })
    fireEvent.click(screen.getByRole('button', { name: 'Launch Helix' }))

    await waitFor(() => expect(mockNavigateReplace).toHaveBeenCalledWith(
      'org_bot_session',
      { org_id: 'new-org', bot_id: 'chief-of-staff', intro: '1' },
    ))
  })

  it('shows benefits rather than empty billing fields before subscription', async () => {
    mockState.walletStatus = 'not_subscribed'
    renderOnboarding()

    fireEvent.click(
      screen.getByRole('button', { name: /continue with this organization/i }),
    )

    await waitFor(() => {
      expect(
        screen.getByText(/full linux desktop sandboxes/i),
      ).toBeInTheDocument()
    })
    expect(screen.queryByText(/status: not_subscribed/i)).not.toBeInTheDocument()
    expect(screen.queryByText(/current balance:/i)).not.toBeInTheDocument()
    expect(screen.queryByText(/includes .*AI credits/i)).not.toBeInTheDocument()
    expect(screen.getByText(/card will not be charged for 72 hours/i)).toBeInTheDocument()
    expect(screen.getByText(/automatically continues for \$499\/month/i)).toBeInTheDocument()
    expect(screen.getByText(/cancel before the trial ends/i)).toBeInTheDocument()
  })

  it('offers the 72-hour trial CTA to a user who has not completed onboarding', async () => {
    mockState.walletStatus = 'not_subscribed'
    setAccountWithOrgs(
      [{ id: 'org-1', name: 'my-org', display_name: 'My Org', owner: 'user-1', member: true, viewer_role: 'owner' }],
      { onboarding_completed: false },
    )
    renderOnboarding()

    fireEvent.click(
      screen.getByRole('button', { name: /continue with this organization/i }),
    )

    await waitFor(() => {
      expect(screen.getByRole('button', { name: /start 72-hour free trial/i })).toBeEnabled()
    })
  })

  it('shows a plain subscribe CTA for an already-onboarded user', async () => {
    mockState.walletStatus = 'not_subscribed'
    setAccountWithOrgs(
      [{ id: 'org-1', name: 'my-org', display_name: 'My Org', owner: 'user-1', member: true, viewer_role: 'owner' }],
      { onboarding_completed: true },
    )
    renderOnboarding()

    fireEvent.click(
      screen.getByRole('button', { name: /continue with this organization/i }),
    )

    await waitFor(() => {
      expect(screen.getByRole('button', { name: /subscribe/i })).toBeEnabled()
    })
    expect(screen.queryByRole('button', { name: /free trial/i })).not.toBeInTheDocument()
    expect(screen.queryByText(/card will not be charged for 72 hours/i)).not.toBeInTheDocument()
    expect(screen.getByText(/subscribe to helix business for \$499\/month, charged today/i)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /subscribe/i })).toBeEnabled()
  })
})
