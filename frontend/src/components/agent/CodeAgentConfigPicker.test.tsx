import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { ReactElement, useState } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import {
  TypesCodeAgentCredentialType,
  TypesCodeAgentExecutionConfig,
  TypesCodeAgentRuntime,
  TypesProviderEndpointType,
  TypesProviderEndpointStatus,
} from '../../api/api'
import CodeAgentConfigPicker from './CodeAgentConfigPicker'
import { CodeAgentConfigChangeSource } from '../../utils/codeAgentExecutionConfig'

const harnessState = vi.hoisted(() => ({ harnesses: [] as any[] }))
const providerState = vi.hoisted(() => ({ providers: [] as any[] }))
const routerState = vi.hoisted(() => ({ name: 'org_chat' }))
const orgSettingsState = vi.hoisted(() => ({
  data: { specs: [] } as any,
  isLoading: false,
  isFetching: false,
  isError: false,
}))
const navigate = vi.hoisted(() => vi.fn())
const getInteractiveEmbedModel = vi.hoisted(() => vi.fn())
const updateInteractiveEmbedModel = vi.hoisted(() => vi.fn())
const snackbarSuccess = vi.hoisted(() => vi.fn())
const snackbarError = vi.hoisted(() => vi.fn())

vi.mock('../../hooks/useCodeAgentModelCatalogue', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../hooks/useCodeAgentModelCatalogue')>()
  const { testCodeAgentModels } = await import('../../hooks/useCodeAgentModelCatalogue.fixture')
  const catalogue = actual.codeAgentModelCatalogue({ code_agent_models: testCodeAgentModels })
  return { ...actual, useCodeAgentModelCatalogue: () => catalogue }
})

vi.mock('../../services/orgService', () => ({
  useGetOrgByName: () => ({ data: { id: 'org-1', display_name: 'Probably' }, isLoading: false }),
}))
vi.mock('../../services/providersService', () => ({
  useListProviders: () => ({ data: providerState.providers, isLoading: false }),
}))
vi.mock('../../hooks/useRouter', () => ({
  default: () => ({ name: routerState.name, params: { org_id: 'test-org' }, navigate }),
}))
vi.mock('../../hooks/useApi', () => ({
  default: () => ({
    getApiClient: () => ({
      v1SpecTasksInteractiveEmbedModelDetail: getInteractiveEmbedModel,
      v1SpecTasksInteractiveEmbedModelPartialUpdate: updateInteractiveEmbedModel,
    }),
  }),
}))
vi.mock('../../hooks/useSnackbar', () => ({
  default: () => ({ success: snackbarSuccess, error: snackbarError }),
}))
vi.mock('../account/ClaudeSubscriptionConnect', () => ({
  useClaudeSubscriptions: () => ({ data: [] }),
}))
vi.mock('../../services/codexSubscriptionsService', () => ({
  useCodexSubscriptions: () => ({ data: [] }),
}))
vi.mock('../../services/helixOrgService', () => ({
  useHelixOrgSettings: () => orgSettingsState,
}))
vi.mock('../../services/codeAgentHarnessesService', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../services/codeAgentHarnessesService')>()),
  useOrgCodeAgentHarnesses: () => ({
    data: harnessState.harnesses,
    isLoading: false,
    isFetching: false,
  }),
}))

function renderPicker(ui: ReactElement) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const result = render(<QueryClientProvider client={client}>{ui}</QueryClientProvider>)
  return {
    ...result,
    rerender: (next: ReactElement) => result.rerender(
      <QueryClientProvider client={client}>{next}</QueryClientProvider>,
    ),
  }
}

function AutoSelectingPicker({
  onChange,
  initial,
}: {
  onChange?: (value: TypesCodeAgentExecutionConfig, source: CodeAgentConfigChangeSource) => void
  initial?: TypesCodeAgentExecutionConfig
}) {
  const [value, setValue] = useState<TypesCodeAgentExecutionConfig | undefined>(initial)
  return (
    <CodeAgentConfigPicker
      value={value}
      autoSelectDefault
      onChange={(next, source) => {
        onChange?.(next, source)
        setValue(next)
      }}
    />
  )
}

describe('CodeAgentConfigPicker', () => {
  beforeEach(() => {
    navigate.mockClear()
    routerState.name = 'org_chat'
    getInteractiveEmbedModel.mockReset()
    updateInteractiveEmbedModel.mockReset()
    snackbarSuccess.mockReset()
    snackbarError.mockReset()
    orgSettingsState.data = { specs: [] }
    orgSettingsState.isLoading = false
    orgSettingsState.isFetching = false
    orgSettingsState.isError = false
    providerState.providers = [
      {
        id: 'provider-1',
        name: 'OpenAI',
        endpoint_type: TypesProviderEndpointType.ProviderEndpointTypeGlobal,
        status: TypesProviderEndpointStatus.ProviderEndpointStatusOK,
        available_models: [
          { id: 'api-model', enabled: true, type: 'text' },
          { id: 'gpt-5.6-sol', enabled: true, type: 'text' },
          { id: 'gpt-5.6-terra', enabled: true, type: 'text' },
        ],
      },
      {
        id: 'provider-2',
        name: 'Anthropic',
        endpoint_type: TypesProviderEndpointType.ProviderEndpointTypeGlobal,
        status: TypesProviderEndpointStatus.ProviderEndpointStatusOK,
        available_models: [
          { id: 'claude-api-model', enabled: true, type: 'chat' },
          { id: 'claude-opus-5', enabled: true, type: 'chat' },
          { id: 'claude-fable-5', enabled: true, type: 'chat' },
        ],
      },
    ]
    harnessState.harnesses = [
      TypesCodeAgentRuntime.CodeAgentRuntimeZedAgent,
      TypesCodeAgentRuntime.CodeAgentRuntimeGooseCode,
      TypesCodeAgentRuntime.CodeAgentRuntimeQwenCode,
      TypesCodeAgentRuntime.CodeAgentRuntimeClaudeCode,
      TypesCodeAgentRuntime.CodeAgentRuntimeCodexCLI,
      TypesCodeAgentRuntime.CodeAgentRuntimeOpenCode,
    ].map((runtime) => ({
      runtime,
      enabled: true,
      supports_subscription: runtime === TypesCodeAgentRuntime.CodeAgentRuntimeClaudeCode
        || runtime === TypesCodeAgentRuntime.CodeAgentRuntimeCodexCLI,
      viewer_has_subscription: runtime === TypesCodeAgentRuntime.CodeAgentRuntimeClaudeCode,
      subscription_enabled: runtime === TypesCodeAgentRuntime.CodeAgentRuntimeClaudeCode,
    }))
  })

  it('offers only harnesses enabled by the organization', () => {
    harnessState.harnesses = harnessState.harnesses.map((harness) =>
      harness.runtime === TypesCodeAgentRuntime.CodeAgentRuntimeCodexCLI
        ? { ...harness, enabled: false }
        : harness)
    renderPicker(<CodeAgentConfigPicker onChange={vi.fn()} />)

    fireEvent.click(screen.getByRole('button', { name: 'Change coding agent' }))
    expect(screen.getByRole('button', { name: 'Claude Code' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Qwen Code' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Codex' })).not.toBeInTheDocument()
  })

  it('offers models from every allowed provider without org model pinning', () => {
    renderPicker(<CodeAgentConfigPicker onChange={vi.fn()} />)
    fireEvent.click(screen.getByRole('button', { name: 'Change coding agent' }))

    expect(screen.getByText('api-model')).toBeInTheDocument()
    expect(screen.getByText('claude-api-model')).toBeInTheDocument()
    expect(screen.getAllByText('Global / OpenAI').length).toBeGreaterThan(0)
    expect(screen.getAllByText('Global / Anthropic').length).toBeGreaterThan(0)
  })

  it('offers to apply the complete bot settings when the chat differs', () => {
    const onChange = vi.fn()
    const botSettings: TypesCodeAgentExecutionConfig = {
      runtime: TypesCodeAgentRuntime.CodeAgentRuntimeGooseCode,
      credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeAPIKey,
      provider_ref: 'provider-1',
      model: 'api-model',
      reasoning_effort: 'high',
      goose_recipe_repo_url: 'https://example.com/recipes.git',
      goose_recipes: [{ name: 'review', path: 'recipes/review.yaml' }],
    }
    renderPicker(
      <CodeAgentConfigPicker
        onChange={onChange}
        value={{
          runtime: TypesCodeAgentRuntime.CodeAgentRuntimeOpenCode,
          credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeAPIKey,
          provider_ref: 'provider-1',
          model: 'api-model',
        }}
        botDefaultConfig={botSettings}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Change coding agent' }))
    expect(screen.getByText('Bot settings')).toBeInTheDocument()
    expect(screen.getByText('Current chat')).toBeInTheDocument()
    expect(screen.getAllByText(/api-model - Global \/ OpenAI/)).toHaveLength(2)
    fireEvent.click(screen.getByRole('button', { name: 'Use bot settings' }))

    expect(onChange).toHaveBeenCalledWith(botSettings, 'user')
  })

  it('detects a bot setting that differs only by Codex service tier', () => {
    const onChange = vi.fn()
    const current: TypesCodeAgentExecutionConfig = {
      runtime: TypesCodeAgentRuntime.CodeAgentRuntimeCodexCLI,
      credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeSubscription,
      model: 'gpt-6-sol',
    }
    renderPicker(
      <CodeAgentConfigPicker
        onChange={onChange}
        value={current}
        botDefaultConfig={{ ...current, service_tier: 'fast' }}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Change coding agent' }))
    fireEvent.click(screen.getByRole('button', { name: 'Use bot settings' }))

    expect(onChange).toHaveBeenCalledWith({ ...current, service_tier: 'fast' }, 'user')
  })

  it('does not offer bot settings when the chat already matches them', () => {
    const config: TypesCodeAgentExecutionConfig = {
      runtime: TypesCodeAgentRuntime.CodeAgentRuntimeOpenCode,
      credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeAPIKey,
      provider_ref: 'provider-1',
      model: 'api-model',
    }
    renderPicker(
      <CodeAgentConfigPicker onChange={vi.fn()} value={config} botDefaultConfig={{ ...config }} />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Change coding agent' }))
    expect(screen.queryByRole('button', { name: 'Use bot settings' })).not.toBeInTheDocument()
  })

  it('hides models from providers disabled for the selected harness', () => {
    providerState.providers = providerState.providers.map((provider) => ({
      ...provider,
      endpoint_type: TypesProviderEndpointType.ProviderEndpointTypeOrg,
    }))
    harnessState.harnesses = harnessState.harnesses.map((harness) =>
      harness.runtime === TypesCodeAgentRuntime.CodeAgentRuntimeZedAgent
        ? { ...harness, provider_refs: ['provider-2'] }
        : harness)
    renderPicker(<CodeAgentConfigPicker onChange={vi.fn()} />)
    fireEvent.click(screen.getByRole('button', { name: 'Change coding agent' }))

    expect(screen.queryByText('api-model')).not.toBeInTheDocument()
    expect(screen.queryByText('Probably / OpenAI')).not.toBeInTheDocument()
    expect(screen.getByText('claude-api-model')).toBeInTheDocument()
    expect(screen.getAllByText('Probably / Anthropic').length).toBeGreaterThan(0)
  })

  it('treats an explicit empty provider list as API providers disabled', () => {
    harnessState.harnesses = harnessState.harnesses.map((harness) =>
      harness.runtime === TypesCodeAgentRuntime.CodeAgentRuntimeZedAgent
        ? { ...harness, provider_refs: [] }
        : harness)
    renderPicker(<CodeAgentConfigPicker onChange={vi.fn()} />)
    fireEvent.click(screen.getByRole('button', { name: 'Change coding agent' }))

    expect(screen.queryByText('api-model')).not.toBeInTheDocument()
    expect(screen.queryByText('claude-api-model')).not.toBeInTheDocument()
  })

  it('does not expose cached models from a disconnected provider', () => {
    providerState.providers = providerState.providers.map((provider) =>
      provider.name === 'Anthropic'
        ? { ...provider, status: TypesProviderEndpointStatus.ProviderEndpointStatusError }
        : provider)
    renderPicker(<CodeAgentConfigPicker onChange={vi.fn()} />)
    fireEvent.click(screen.getByRole('button', { name: 'Change coding agent' }))
    fireEvent.click(screen.getByRole('button', { name: 'Claude Code' }))

    expect(screen.queryByText('claude-opus-5')).not.toBeInTheDocument()
    expect(screen.queryByText('claude-fable-5')).not.toBeInTheDocument()
  })

  it('exposes only the credential mode selected in organization settings', () => {
    renderPicker(<CodeAgentConfigPicker onChange={vi.fn()} />)
    fireEvent.click(screen.getByRole('button', { name: 'Change coding agent' }))

    fireEvent.click(screen.getByRole('button', { name: 'Claude Code' }))
    expect(screen.getByText('Claude Opus 5.5 (1M context, recommended)')).toBeInTheDocument()
    expect(screen.getAllByText('Claude subscription').length).toBeGreaterThan(0)
    expect(screen.getAllByText(/Claude Fable 5/).length).toBeGreaterThan(0)
    expect(screen.queryByText('api-model')).not.toBeInTheDocument()
    expect(screen.queryByText('claude-api-model')).not.toBeInTheDocument()
    expect(screen.queryByText('Credentials')).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Codex' }))
    expect(screen.queryByText('GPT-6 Sol')).not.toBeInTheDocument()
    expect(screen.getByText('gpt-5.6-terra')).toBeInTheDocument()
    expect(screen.queryByText('claude-fable-5')).not.toBeInTheDocument()
  })

  it('hides subscription models when that source is disabled in settings', () => {
    harnessState.harnesses = harnessState.harnesses.map((harness) =>
      harness.runtime === TypesCodeAgentRuntime.CodeAgentRuntimeClaudeCode
        ? { ...harness, subscription_enabled: false }
        : harness)
    renderPicker(<CodeAgentConfigPicker onChange={vi.fn()} />)
    fireEvent.click(screen.getByRole('button', { name: 'Change coding agent' }))
    fireEvent.click(screen.getByRole('button', { name: 'Claude Code' }))

    expect(screen.queryByText('Claude Opus 5.5 (1M context, recommended)')).not.toBeInTheDocument()
    expect(screen.getByText('claude-fable-5')).toBeInTheDocument()
  })

  it('stores subscription credentials when a subscription model is selected', () => {
    const onChange = vi.fn()
    renderPicker(<CodeAgentConfigPicker onChange={onChange} />)
    fireEvent.click(screen.getByRole('button', { name: 'Change coding agent' }))
    fireEvent.click(screen.getByRole('button', { name: 'Claude Code' }))
    fireEvent.click(screen.getByText('Claude Opus 5.5 (1M context, recommended)'))

    expect(onChange).toHaveBeenCalledWith(expect.objectContaining({
      runtime: TypesCodeAgentRuntime.CodeAgentRuntimeClaudeCode,
      credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeSubscription,
      provider_ref: undefined,
      model: 'claude-opus-5-5',
    }), 'user')
  })

  it('defaults a new task to Claude Opus when Claude subscription is available', async () => {
    const onChange = vi.fn()
    renderPicker(<AutoSelectingPicker onChange={onChange} />)

    await waitFor(() => expect(onChange).toHaveBeenCalledWith({
      runtime: TypesCodeAgentRuntime.CodeAgentRuntimeClaudeCode,
      credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeSubscription,
      model: 'claude-opus-5-5',
    }, 'auto'))
    expect(screen.getByRole('button', { name: 'Change coding agent' })).toHaveTextContent('Claude Opus 5.5')
  })

  it('inherits the org model for a runtime-only project before the first available model', async () => {
    harnessState.harnesses = harnessState.harnesses.map((harness) => ({
      ...harness,
      viewer_has_subscription: false,
      subscription_enabled: false,
    }))
    providerState.providers = [
      {
        id: 'provider-2',
        name: 'Anthropic',
        status: TypesProviderEndpointStatus.ProviderEndpointStatusOK,
        available_models: [{ id: 'claude-fable-5', enabled: true, type: 'chat' }],
      },
      {
        id: 'provider-3',
        name: 'Z.AI',
        status: TypesProviderEndpointStatus.ProviderEndpointStatusOK,
        available_models: [{ id: 'glm-5.3-flash', enabled: true, type: 'chat' }],
      },
    ]
    orgSettingsState.data = { specs: [{
      key: 'agent.default',
      value: JSON.stringify({
        code_agent_runtime: 'opencode',
        code_agent_credential_type: 'api_key',
        provider: 'provider-3',
        model: 'glm-5.3-flash',
        reasoning_effort: 'none',
      }),
    }] }
    const onChange = vi.fn()
    renderPicker(<AutoSelectingPicker
      onChange={onChange}
      initial={{ runtime: TypesCodeAgentRuntime.CodeAgentRuntimeOpenCode }}
    />)

    await waitFor(() => expect(onChange).toHaveBeenCalledWith({
      runtime: TypesCodeAgentRuntime.CodeAgentRuntimeOpenCode,
      credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeAPIKey,
      provider_ref: 'provider-3',
      model: 'glm-5.3-flash',
      reasoning_effort: 'none',
    }, 'auto'))
  })

  it('keeps a complete valid project config over a conflicting org default', async () => {
    orgSettingsState.data = { specs: [{
      key: 'agent.default',
      value: JSON.stringify({
        code_agent_runtime: 'opencode',
        code_agent_credential_type: 'api_key',
        provider: 'provider-1',
        model: 'api-model',
      }),
    }] }
    const onChange = vi.fn()
    renderPicker(<AutoSelectingPicker
      onChange={onChange}
      initial={{
        runtime: TypesCodeAgentRuntime.CodeAgentRuntimeOpenCode,
        credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeAPIKey,
        provider_ref: 'provider-2',
        model: 'claude-fable-5',
      }}
    />)

    await waitFor(() => expect(onChange).not.toHaveBeenCalled())
  })

  it('ignores an org default for a different explicit runtime', async () => {
    harnessState.harnesses = harnessState.harnesses.map((harness) => ({
      ...harness,
      viewer_has_subscription: false,
      subscription_enabled: false,
    }))
    orgSettingsState.data = { specs: [{
      key: 'agent.default',
      value: JSON.stringify({
        code_agent_runtime: 'zed_agent',
        code_agent_credential_type: 'api_key',
        provider: 'provider-2',
        model: 'claude-fable-5',
      }),
    }] }
    const onChange = vi.fn()
    renderPicker(<AutoSelectingPicker
      onChange={onChange}
      initial={{ runtime: TypesCodeAgentRuntime.CodeAgentRuntimeOpenCode }}
    />)

    await waitFor(() => expect(onChange).toHaveBeenCalledWith({
      runtime: TypesCodeAgentRuntime.CodeAgentRuntimeOpenCode,
      credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeAPIKey,
      provider_ref: 'provider-1',
      model: 'api-model',
    }, 'auto'))
  })

  it('ignores an org default whose harness is disabled', async () => {
    harnessState.harnesses = harnessState.harnesses.map((harness) =>
      harness.runtime === TypesCodeAgentRuntime.CodeAgentRuntimeOpenCode
        ? { ...harness, enabled: false }
        : harness)
    orgSettingsState.data = { specs: [{
      key: 'agent.default',
      value: JSON.stringify({
        code_agent_runtime: 'opencode',
        code_agent_credential_type: 'api_key',
        provider: 'provider-2',
        model: 'claude-fable-5',
      }),
    }] }
    const onChange = vi.fn()
    renderPicker(<AutoSelectingPicker onChange={onChange} />)

    await waitFor(() => expect(onChange).toHaveBeenCalledWith({
      runtime: TypesCodeAgentRuntime.CodeAgentRuntimeClaudeCode,
      credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeSubscription,
      model: 'claude-opus-5-5',
    }, 'auto'))
  })

  it('waits for org defaults before auto-selecting', async () => {
    orgSettingsState.data = undefined
    orgSettingsState.isLoading = true
    orgSettingsState.isFetching = true
    const onChange = vi.fn()
    const picker = () => <AutoSelectingPicker
        onChange={onChange}
        initial={{ runtime: TypesCodeAgentRuntime.CodeAgentRuntimeOpenCode }}
      />
    const view = renderPicker(picker())

    await waitFor(() => expect(onChange).not.toHaveBeenCalled())

    orgSettingsState.data = { specs: [{
      key: 'agent.default',
      value: JSON.stringify({
        code_agent_runtime: 'opencode',
        code_agent_credential_type: 'api_key',
        provider: 'provider-2',
        model: 'claude-fable-5',
      }),
    }] }
    orgSettingsState.isLoading = false
    orgSettingsState.isFetching = false
    view.rerender(picker())

    await waitFor(() => expect(onChange).toHaveBeenCalledWith(expect.objectContaining({
      runtime: TypesCodeAgentRuntime.CodeAgentRuntimeOpenCode,
      provider_ref: 'provider-2',
      model: 'claude-fable-5',
    }), 'auto'))
  })

  it('falls back within the selected runtime when the org default is unavailable', async () => {
    harnessState.harnesses = harnessState.harnesses.map((harness) => ({
      ...harness,
      viewer_has_subscription: false,
      subscription_enabled: false,
    }))
    orgSettingsState.data = { specs: [{
      key: 'agent.default',
      value: JSON.stringify({
        code_agent_runtime: 'opencode',
        code_agent_credential_type: 'api_key',
        provider: 'provider-2',
        model: 'disabled-model',
      }),
    }] }
    const onChange = vi.fn()
    renderPicker(<AutoSelectingPicker
      onChange={onChange}
      initial={{ runtime: TypesCodeAgentRuntime.CodeAgentRuntimeOpenCode }}
    />)

    await waitFor(() => expect(onChange).toHaveBeenCalledWith({
      runtime: TypesCodeAgentRuntime.CodeAgentRuntimeOpenCode,
      credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeAPIKey,
      provider_ref: 'provider-1',
      model: 'api-model',
    }, 'auto'))
  })

  it('does not choose an arbitrary model when org settings fail to load', async () => {
    orgSettingsState.data = undefined
    orgSettingsState.isError = true
    const onChange = vi.fn()
    renderPicker(<AutoSelectingPicker onChange={onChange} />)

    await waitFor(() => expect(onChange).not.toHaveBeenCalled())
  })

  it('defaults a new task to GPT-6 Sol when only Codex subscription is available', async () => {
    harnessState.harnesses = harnessState.harnesses.map((harness) => ({
      ...harness,
      viewer_has_subscription: harness.runtime === TypesCodeAgentRuntime.CodeAgentRuntimeCodexCLI,
      subscription_enabled: harness.runtime === TypesCodeAgentRuntime.CodeAgentRuntimeCodexCLI,
    }))
    const onChange = vi.fn()
    renderPicker(<AutoSelectingPicker onChange={onChange} />)

    await waitFor(() => expect(onChange).toHaveBeenCalledWith({
      runtime: TypesCodeAgentRuntime.CodeAgentRuntimeCodexCLI,
      credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeSubscription,
      model: 'gpt-6-sol',
    }, 'auto'))
  })

  it('selects GPT-6.1 Sol from a Codex subscription and preserves medium effort', () => {
    harnessState.harnesses = harnessState.harnesses.map((harness) =>
      harness.runtime === TypesCodeAgentRuntime.CodeAgentRuntimeCodexCLI
        ? { ...harness, viewer_has_subscription: true, subscription_enabled: true }
        : harness)
    const onChange = vi.fn()
    renderPicker(<CodeAgentConfigPicker
      value={{
        runtime: TypesCodeAgentRuntime.CodeAgentRuntimeCodexCLI,
        credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeSubscription,
        model: 'gpt-6-sol',
        reasoning_effort: 'medium',
      }}
      onChange={onChange}
    />)

    fireEvent.click(screen.getByRole('button', { name: 'Change coding agent' }))
    fireEvent.click(screen.getByRole('button', { name: 'Codex' }))
    fireEvent.click(screen.getByText('GPT-6.1 Sol'))

    expect(onChange).toHaveBeenCalledWith(expect.objectContaining({
      runtime: TypesCodeAgentRuntime.CodeAgentRuntimeCodexCLI,
      credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeSubscription,
      provider_ref: undefined,
      model: 'gpt-6.1-sol',
      reasoning_effort: 'medium',
    }), 'user')
  })

  it('defaults a new task to Claude Opus from a connected Anthropic provider', async () => {
    harnessState.harnesses = harnessState.harnesses.map((harness) => ({
      ...harness,
      viewer_has_subscription: false,
      subscription_enabled: false,
    }))
    const onChange = vi.fn()
    renderPicker(<AutoSelectingPicker onChange={onChange} />)

    await waitFor(() => expect(onChange).toHaveBeenCalledWith({
      runtime: TypesCodeAgentRuntime.CodeAgentRuntimeClaudeCode,
      credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeAPIKey,
      provider_ref: 'provider-2',
      model: 'claude-opus-5',
    }, 'auto'))
    expect(screen.getByRole('button', { name: 'Change coding agent' })).toHaveTextContent('claude-opus-5')
  })

  it('keeps the last known harness when it is still available', async () => {
    harnessState.harnesses = harnessState.harnesses.map((harness) => ({
      ...harness,
      viewer_has_subscription: false,
      subscription_enabled: false,
    }))
    const onChange = vi.fn()
    renderPicker(
      <AutoSelectingPicker
        onChange={onChange}
        initial={{
          runtime: TypesCodeAgentRuntime.CodeAgentRuntimeOpenCode,
          credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeAPIKey,
          provider_ref: 'provider-1',
          model: 'api-model',
        }}
      />,
    )

    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'Change coding agent' })).toHaveTextContent('api-model')
    })
    expect(onChange).not.toHaveBeenCalled()
  })

  it('replaces a stored API config when that provider is disconnected', async () => {
    harnessState.harnesses = harnessState.harnesses.map((harness) => ({
      ...harness,
      viewer_has_subscription: false,
      subscription_enabled: false,
    }))
    providerState.providers = providerState.providers.map((provider) =>
      provider.name === 'Anthropic'
        ? { ...provider, status: TypesProviderEndpointStatus.ProviderEndpointStatusError }
        : provider)
    const onChange = vi.fn()
    renderPicker(
      <AutoSelectingPicker
        onChange={onChange}
        initial={{
          runtime: TypesCodeAgentRuntime.CodeAgentRuntimeClaudeCode,
          credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeAPIKey,
          provider_ref: 'provider-2',
          model: 'claude-opus-5',
        }}
      />,
    )

    await waitFor(() => expect(onChange).toHaveBeenCalledWith({
      runtime: TypesCodeAgentRuntime.CodeAgentRuntimeCodexCLI,
      credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeAPIKey,
      provider_ref: 'provider-1',
      model: 'gpt-5.6-sol',
    }, 'auto'))
  })

  it('writes the provider and model selected in chat into the task config', () => {
    providerState.providers = providerState.providers.map((provider) =>
      provider.id === 'provider-2'
        ? { ...provider, name: 'user/anthropic', endpoint_type: TypesProviderEndpointType.ProviderEndpointTypeOrg }
        : provider)
    harnessState.harnesses = harnessState.harnesses.map((harness) =>
      harness.runtime === TypesCodeAgentRuntime.CodeAgentRuntimeClaudeCode
        ? { ...harness, subscription_enabled: false }
        : harness)
    const onChange = vi.fn()
    renderPicker(<CodeAgentConfigPicker onChange={onChange} />)
    fireEvent.click(screen.getByRole('button', { name: 'Change coding agent' }))
    fireEvent.click(screen.getByRole('button', { name: 'Claude Code' }))
    const option = screen.getByRole('button', { name: 'Select claude-fable-5 from Probably / Anthropic' })
    expect(option).toHaveTextContent('Probably / Anthropic')
    fireEvent.click(option)

    expect(onChange).toHaveBeenCalledWith(expect.objectContaining({
      credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeAPIKey,
      provider_ref: 'provider-2',
      model: 'claude-fable-5',
    }), 'user')
  })

  it('shows duplicate vendor scopes and stores the selected endpoint ID', () => {
    providerState.providers = [
      {
        id: 'pe_org_anthropic',
        name: 'user/anthropic',
        endpoint_type: TypesProviderEndpointType.ProviderEndpointTypeOrg,
        status: TypesProviderEndpointStatus.ProviderEndpointStatusOK,
        available_models: [{ id: 'org-claude', enabled: true, type: 'chat' }],
      },
      {
        id: 'global/anthropic',
        name: 'anthropic',
        endpoint_type: TypesProviderEndpointType.ProviderEndpointTypeGlobal,
        status: TypesProviderEndpointStatus.ProviderEndpointStatusOK,
        available_models: [{ id: 'global-claude', enabled: true, type: 'chat' }],
      },
    ]
    const onChange = vi.fn()
    renderPicker(<CodeAgentConfigPicker onChange={onChange} />)
    fireEvent.click(screen.getByRole('button', { name: 'Change coding agent' }))
    fireEvent.click(screen.getByRole('button', { name: 'Zed Agent' }))

    expect(screen.getByText('Probably / Anthropic')).toBeInTheDocument()
    expect(screen.getByText('Global / Anthropic')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Select global-claude from Global / Anthropic' }))

    expect(onChange).toHaveBeenCalledWith(expect.objectContaining({
      provider_ref: 'global/anthropic',
      model: 'global-claude',
    }), 'user')
  })

  it('keeps older native models in a collapsed legacy section', () => {
    renderPicker(<CodeAgentConfigPicker onChange={vi.fn()} />)
    fireEvent.click(screen.getByRole('button', { name: 'Change coding agent' }))
    fireEvent.click(screen.getByRole('button', { name: 'Claude Code' }))

    expect(screen.getByText('Claude Opus 5.5 (1M context, recommended)')).toBeInTheDocument()
    expect(screen.getAllByText(/Claude Fable 5/).length).toBeGreaterThan(0)
    expect(screen.queryByText('Claude Opus 4.8 (1M context)')).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Show Legacy models' }))
    expect(screen.getByText('Claude Opus 4.8 (1M context)')).toBeInTheDocument()
    expect(screen.queryByText('claude-api-model')).not.toBeInTheDocument()
  })

  it('routes to organization settings when no harness is enabled', async () => {
    harnessState.harnesses = harnessState.harnesses.map((harness) => ({ ...harness, enabled: false }))
    renderPicker(<CodeAgentConfigPicker onChange={vi.fn()} />)

    fireEvent.click(screen.getByRole('button', { name: 'Change coding agent' }))
    const dialog = within(await screen.findByRole('dialog'))
    fireEvent.click(dialog.getByRole('button', { name: 'Configure' }))
    expect(navigate).toHaveBeenCalledWith('org_providers', { org_id: 'test-org' })
  })

  it('does not advertise a stored config for a disabled harness', () => {
    harnessState.harnesses = harnessState.harnesses.map((harness) => ({ ...harness, enabled: false }))
    renderPicker(
      <CodeAgentConfigPicker
        onChange={vi.fn()}
        value={{
          runtime: TypesCodeAgentRuntime.CodeAgentRuntimeClaudeCode,
          credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeAPIKey,
          provider_ref: 'provider-1',
          model: 'api-model',
        }}
      />,
    )

    const trigger = screen.getByRole('button', { name: 'Change coding agent' })
    expect(trigger).toHaveTextContent('Configure runtime')
    expect(trigger).not.toHaveTextContent('api-model')
  })

  it('shows a task-owned config read-only on embed routes without inventory', () => {
    routerState.name = 'embed_task'
    harnessState.harnesses = []
    providerState.providers = []
    renderPicker(
      <CodeAgentConfigPicker
        onChange={vi.fn()}
        value={{
          runtime: TypesCodeAgentRuntime.CodeAgentRuntimeOpenCode,
          credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeAPIKey,
          provider_ref: 'global/openai',
          model: 'gpt-5.6-sol',
        }}
      />,
    )

    const trigger = screen.getByRole('button', { name: 'Change coding agent' })
    expect(trigger).toHaveTextContent('gpt-5.6-sol')
    expect(trigger).not.toHaveTextContent('Configure runtime')
    expect(trigger).toBeDisabled()
  })

  it('changes only the model for an interactive embed', async () => {
    routerState.name = 'embed_task'
    harnessState.harnesses = []
    providerState.providers = []
    getInteractiveEmbedModel.mockResolvedValue({
      data: {
        model: 'glm-5.3-flash',
        runtime: TypesCodeAgentRuntime.CodeAgentRuntimeOpenCode,
        models: [
          { id: 'glm-5.3-flash' },
          { id: 'glm-5.3-flash-uncensored' },
        ],
      },
    })
    updateInteractiveEmbedModel.mockResolvedValue({
      data: {
        agent_thread_restarted: true,
        model: 'glm-5.3-flash-uncensored',
        runtime: TypesCodeAgentRuntime.CodeAgentRuntimeOpenCode,
        models: [
          { id: 'glm-5.3-flash' },
          { id: 'glm-5.3-flash-uncensored' },
        ],
      },
    })

    renderPicker(
      <CodeAgentConfigPicker
        interactiveEmbedTaskId="task-1"
        onChange={vi.fn()}
      />,
    )

    const trigger = screen.getByRole('button', { name: 'Change coding agent' })
    expect(trigger).toBeDisabled()
    await waitFor(() => expect(trigger).toBeEnabled())
    expect(trigger).toHaveTextContent('glm-5.3-flash')
    fireEvent.click(trigger)
    fireEvent.click(screen.getByRole('button', {
      name: 'Select glm-5.3-flash-uncensored from Current provider',
    }))

    await waitFor(() => expect(updateInteractiveEmbedModel).toHaveBeenCalledWith(
      'task-1',
      { model: 'glm-5.3-flash-uncensored' },
    ))
    expect(snackbarSuccess).toHaveBeenCalledWith('Model changed. Started a new agent thread.')
  })

  it('keeps the embed model picker disabled when the capability request is forbidden', async () => {
    routerState.name = 'embed_task'
    getInteractiveEmbedModel.mockRejectedValue({ response: { data: 'forbidden' } })

    renderPicker(
      <CodeAgentConfigPicker
        interactiveEmbedTaskId="task-1"
        onChange={vi.fn()}
      />,
    )

    const trigger = screen.getByRole('button', { name: 'Change coding agent' })
    await waitFor(() => expect(getInteractiveEmbedModel).toHaveBeenCalled())
    expect(trigger).toBeDisabled()
  })

  it('surfaces an interactive embed model update failure', async () => {
    routerState.name = 'embed_task'
    getInteractiveEmbedModel.mockResolvedValue({
      data: {
        model: 'glm-5.3-flash',
        runtime: TypesCodeAgentRuntime.CodeAgentRuntimeOpenCode,
        models: [{ id: 'glm-5.3-flash' }, { id: 'glm-5.3-flash-uncensored' }],
      },
    })
    updateInteractiveEmbedModel.mockRejectedValue({ response: { data: 'model rejected' } })

    renderPicker(
      <CodeAgentConfigPicker interactiveEmbedTaskId="task-1" onChange={vi.fn()} />,
    )

    const trigger = screen.getByRole('button', { name: 'Change coding agent' })
    await waitFor(() => expect(trigger).toBeEnabled())
    fireEvent.click(trigger)
    fireEvent.click(screen.getByRole('button', {
      name: 'Select glm-5.3-flash-uncensored from Current provider',
    }))

    await waitFor(() => expect(snackbarError).toHaveBeenCalledWith(
      'Failed to change model: model rejected',
    ))
  })

  it('does not mutate an existing task whose provider is no longer allowed', async () => {
    providerState.providers = providerState.providers.map((provider) => ({
      ...provider,
      endpoint_type: TypesProviderEndpointType.ProviderEndpointTypeOrg,
    }))
    harnessState.harnesses = harnessState.harnesses.map((harness) =>
      harness.runtime === TypesCodeAgentRuntime.CodeAgentRuntimeClaudeCode
        ? { ...harness, subscription_enabled: false, provider_refs: ['provider-2'] }
        : harness)
    const onChange = vi.fn()
    renderPicker(
      <CodeAgentConfigPicker
        onChange={onChange}
        value={{
          runtime: TypesCodeAgentRuntime.CodeAgentRuntimeClaudeCode,
          credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeAPIKey,
          provider_ref: 'provider-1',
          model: 'api-model',
        }}
      />,
    )

    await waitFor(() => expect(onChange).not.toHaveBeenCalled())
    expect(screen.getByRole('button', { name: 'Change coding agent' })).toHaveTextContent('Configure runtime')
  })

  it('picks another harness when the last known one is no longer enabled', async () => {
    harnessState.harnesses = harnessState.harnesses.map((harness) =>
      harness.runtime === TypesCodeAgentRuntime.CodeAgentRuntimeZedAgent
        ? { ...harness, enabled: false }
        : harness)
    const onChange = vi.fn()
    renderPicker(
      <AutoSelectingPicker
        onChange={onChange}
        initial={{
          runtime: TypesCodeAgentRuntime.CodeAgentRuntimeZedAgent,
          credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeAPIKey,
          provider_ref: 'provider-1',
          model: 'api-model',
        }}
      />,
    )

    await waitFor(() => expect(onChange).toHaveBeenCalledWith({
      runtime: TypesCodeAgentRuntime.CodeAgentRuntimeClaudeCode,
      credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeSubscription,
      model: 'claude-opus-5-5',
    }, 'auto'))
  })

  it('defaults to Codex Sol when OpenAI is the only connected native provider', async () => {
    harnessState.harnesses = harnessState.harnesses.map((harness) => ({
      ...harness,
      enabled: harness.runtime === TypesCodeAgentRuntime.CodeAgentRuntimeCodexCLI,
      viewer_has_subscription: false,
    }))
    providerState.providers = providerState.providers.map((provider) =>
      provider.name === 'Anthropic'
        ? { ...provider, status: TypesProviderEndpointStatus.ProviderEndpointStatusError }
        : provider)
    const onChange = vi.fn()
    renderPicker(<AutoSelectingPicker onChange={onChange} />)

    await waitFor(() => expect(onChange).toHaveBeenCalledWith({
      runtime: TypesCodeAgentRuntime.CodeAgentRuntimeCodexCLI,
      credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeAPIKey,
      provider_ref: 'provider-1',
      model: 'gpt-5.6-sol',
    }, 'auto'))
    expect(screen.getByRole('button', { name: 'Change coding agent' })).toHaveTextContent('gpt-5.6-sol')
  })
})
