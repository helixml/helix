import { createRef } from 'react'
import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'

import CodingAgentForm, { CodingAgentFormHandle } from './CodingAgentForm'

vi.mock('../../hooks/useCodeAgentModelCatalogue', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../hooks/useCodeAgentModelCatalogue')>()
  const { testCodeAgentModels } = await import('../../hooks/useCodeAgentModelCatalogue.fixture')
  const catalogue = actual.codeAgentModelCatalogue({ code_agent_models: testCodeAgentModels })
  return { ...actual, useCodeAgentModelCatalogue: () => catalogue }
})

vi.mock('../../hooks/useApps', () => ({
  default: () => ({ createAgent: vi.fn() }),
}))

vi.mock('../../services/codeAgentHarnessesService', () => ({
  useIsCodeAgentRuntimeEnabled: () => (runtime?: string) => runtime !== 'zed_agent',
}))

vi.mock('./useCodingAgentProviderState', () => ({
  useCodingAgentProviderState: () => ({
    hasAnthropicProvider: false,
    hasClaudeSubscription: true,
    hasCodexSubscription: false,
    hasAntigravitySubscription: true,
  }),
}))

describe('CodingAgentForm', () => {
  it('returns the selected Claude subscription model', () => {
    const ref = createRef<CodingAgentFormHandle>()
    render(
      <CodingAgentForm
        ref={ref}
        value={{
          codeAgentRuntime: 'claude_code',
          claudeCodeMode: 'subscription',
          selectedProvider: '',
          selectedModel: '',
          agentName: 'Claude Code',
        }}
        onChange={vi.fn()}
        recommendedModels={[]}
        showAgentName={false}
        showModelSelection={false}
        showCreateButton={false}
      />,
    )

    fireEvent.mouseDown(screen.getAllByRole('combobox')[1])
    fireEvent.click(screen.getByRole('option', { name: /Claude Fable 5/i }))

    expect(ref.current?.handleGetConfig()).toEqual({
      runtime: 'claude_code',
      credential_type: 'subscription',
      provider_ref: undefined,
      model: 'claude-fable-5',
    })
  })

  it('hides runtimes the organization disabled', () => {
    render(
      <CodingAgentForm
        value={{
          codeAgentRuntime: 'claude_code',
          claudeCodeMode: 'subscription',
          selectedProvider: '',
          selectedModel: '',
          agentName: 'Claude Code',
        }}
        onChange={vi.fn()}
        recommendedModels={[]}
        showAgentName={false}
        showModelSelection={false}
        showCreateButton={false}
      />,
    )

    fireEvent.mouseDown(screen.getAllByRole('combobox')[0])
    expect(screen.getByRole('option', { name: /Codex/ })).toBeInTheDocument()
    expect(screen.queryByRole('option', { name: /Zed Agent/ })).not.toBeInTheDocument()
  })
})
