import { render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'

import AgentConfigForm from './BotRuntimeForm'

vi.mock('../account/ClaudeSubscriptionConnect', () => ({
  useClaudeSubscriptions: () => ({ data: [] }),
}))
vi.mock('../../services/codexSubscriptionsService', () => ({
  useCodexSubscriptions: () => ({ data: [] }),
}))
vi.mock('../../services/antigravitySubscriptionsService', () => ({
  useAntigravitySubscriptions: () => ({ data: [{ id: 'gsub_1', status: 'active' }] }),
}))
vi.mock('../../hooks/useCodeAgentModelCatalogue', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../hooks/useCodeAgentModelCatalogue')>()
  const { testCodeAgentModels } = await import('../../hooks/useCodeAgentModelCatalogue.fixture')
  const catalogue = actual.codeAgentModelCatalogue({ code_agent_models: testCodeAgentModels })
  return { ...actual, useCodeAgentModelCatalogue: () => catalogue }
})
vi.mock('../../services/helixOrgService', () => ({
  useHelixModelsForProvider: vi.fn(),
  useHelixProviders: () => ({ data: [] }),
}))
vi.mock('../create/AdvancedModelPicker', () => ({
  AdvancedModelPicker: () => <div data-testid="advanced-model-picker" />,
}))
vi.mock('../agent/CodeAgentEffortSelect', () => ({
  default: () => null,
  getCodeAgentEffortOptions: () => [],
}))
vi.mock('../agent/AgentHarness', () => ({
  default: () => null,
  getAgentHarnessLabel: (runtime: string) => runtime,
}))
vi.mock('../../services/codeAgentHarnessesService', () => ({
  useIsCodeAgentRuntimeEnabled: () => () => true,
}))

describe('AgentConfigForm', () => {
  it('does not show a subscription as connected when the org cannot use it', () => {
    render(
      <AgentConfigForm
        value={{
          runtime: 'claude_code',
          credentials: 'subscription',
          provider: '',
          model: 'claude-opus-5',
        }}
        onChange={vi.fn()}
        subscriptionAvailability={{ claude: false, codex: false }}
      />,
    )

    expect(screen.getByText('(not available for this organization)')).toBeInTheDocument()
    expect(screen.getByRole('alert')).toHaveTextContent(
      'Enable it under Organization Settings > Providers.',
    )
    expect(screen.getByRole('radio', { name: /Claude Subscription/ })).toBeDisabled()
  })

  it('shows Google Subscription and Antigravity models instead of API key picker', () => {
    render(
      <AgentConfigForm
        value={{
          runtime: 'antigravity_cli',
          credentials: 'subscription',
          provider: '',
          model: 'antigravity-default',
        }}
        onChange={vi.fn()}
      />,
    )

    expect(screen.getByText('Google subscription')).toBeInTheDocument()
    expect(screen.queryByText(/API Key/)).not.toBeInTheDocument()
    expect(screen.queryByTestId('advanced-model-picker')).not.toBeInTheDocument()
    expect(screen.getByText('Gemini Neon (recommended)')).toBeInTheDocument()
  })
})
