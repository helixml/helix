import { describe, expect, it } from 'vitest'
import { buildAppRuntimeSwitchPatch } from './AppSettings'

const catalogue = {
  antigravityModels: [
    { id: 'gemini-4-neon' },
    { id: 'gemini-4-carbon' },
    { id: 'claude-opus-5-5' },
  ],
  defaultAntigravityModel: 'gemini-4-neon',
  codexModels: [
    { id: 'gpt-6-sol' },
    { id: 'gpt-6.3-astra' },
  ],
  defaultCodexModel: 'gpt-6-sol',
  claudeModels: [
    { id: 'claude-opus-5-5' },
  ],
}

describe('buildAppRuntimeSwitchPatch', () => {
  it('replaces an incompatible model when switching into Antigravity', () => {
    const patch = buildAppRuntimeSwitchPatch(
      'antigravity_cli',
      { credentialType: 'api_key', provider: 'openai', model: 'gpt-6-sol' },
      catalogue,
    )
    expect(patch).toEqual({
      code_agent_runtime: 'antigravity_cli',
      code_agent_credential_type: 'subscription',
      provider: '',
      model: 'gemini-4-neon',
    })
  })

  it('preserves a valid Antigravity model when staying/switching into Antigravity', () => {
    const patch = buildAppRuntimeSwitchPatch(
      'antigravity_cli',
      { credentialType: 'subscription', provider: '', model: 'gemini-4-carbon' },
      catalogue,
    )
    expect(patch).toEqual({
      code_agent_runtime: 'antigravity_cli',
      code_agent_credential_type: 'subscription',
      provider: '',
      model: 'gemini-4-carbon',
    })
  })

  it('replaces an Antigravity model with default Codex model when switching to Codex subscription', () => {
    const patch = buildAppRuntimeSwitchPatch(
      'codex_cli',
      { credentialType: 'subscription', provider: '', model: 'gemini-4-neon' },
      catalogue,
    )
    expect(patch).toEqual({
      code_agent_runtime: 'codex_cli',
      code_agent_credential_type: 'subscription',
      provider: '',
      model: 'gpt-6-sol',
    })
  })

  it('resets subscription credentials and model when leaving Antigravity for an API-key runtime', () => {
    const patch = buildAppRuntimeSwitchPatch(
      'zed_agent',
      { credentialType: 'subscription', provider: '', model: 'gemini-4-neon' },
      catalogue,
    )
    expect(patch).toEqual({
      code_agent_runtime: 'zed_agent',
      code_agent_credential_type: 'api_key',
      provider: '',
      model: '',
    })
  })
})
