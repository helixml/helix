// AgentConfigForm is the controlled, presentational agent configuration picker.
// It mirrors the per-agent picker on the Agent settings page
// (AppSettings) — same style and terms — but is state-agnostic: the parent
// owns the value and decides how to persist it (auto-save to an org's config
// on the settings page, or deferred-until-create in the new-org dialog).

import { FC } from 'react'
import Alert from '@mui/material/Alert'
import Box from '@mui/material/Box'
import FormControl from '@mui/material/FormControl'
import FormControlLabel from '@mui/material/FormControlLabel'
import MenuItem from '@mui/material/MenuItem'
import Radio from '@mui/material/Radio'
import RadioGroup from '@mui/material/RadioGroup'
import Select from '@mui/material/Select'
import Stack from '@mui/material/Stack'
import Typography from '@mui/material/Typography'
import CheckCircleIcon from '@mui/icons-material/CheckCircle'
import { ChevronDown } from 'lucide-react'

import { AdvancedModelPicker } from '../create/AdvancedModelPicker'
import { useClaudeSubscriptions } from '../account/ClaudeSubscriptionConnect'
import { useCodexSubscriptions } from '../../services/codexSubscriptionsService'
import { useAntigravitySubscriptions } from '../../services/antigravitySubscriptionsService'
import { useCodeAgentModelCatalogue } from '../../hooks/useCodeAgentModelCatalogue'
import CodeAgentEffortSelect, { getCodeAgentEffortOptions } from '../agent/CodeAgentEffortSelect'
import { useHelixModelsForProvider, useHelixProviders } from '../../services/helixOrgService'
import AgentHarness from '../agent/AgentHarness'
import { codeAgentRuntimeMenuItems } from '../agent/codeAgentRuntimeMenuItems'
import { useIsCodeAgentRuntimeEnabled } from '../../services/codeAgentHarnessesService'

export interface AgentConfigValue {
  runtime: string
  credentials: string
  provider: string
  model: string
  reasoning_effort?: string
}

export interface AgentSubscriptionAvailability {
  claude: boolean
  codex: boolean
  antigravity?: boolean
}

const SelectChevron = (props: { className?: string }) => (
  <ChevronDown
    size={16}
    className={props.className}
    style={{ right: 10, opacity: 0.65, pointerEvents: 'none' }}
  />
)

const outlinedSelectSx = {
  height: 40,
  boxSizing: 'border-box',
  fontSize: '0.875rem',
  borderRadius: 1,
  border: '1px solid',
  borderColor: (theme: { palette: { mode: string } }) =>
    theme.palette.mode === 'dark' ? 'rgba(255,255,255,0.16)' : 'rgba(0,0,0,0.2)',
  '&:hover': {
    borderColor: (theme: { palette: { mode: string } }) =>
      theme.palette.mode === 'dark' ? 'rgba(255,255,255,0.28)' : 'rgba(0,0,0,0.38)',
  },
  '&.Mui-focused': {
    borderColor: '#3b82f6',
  },
  '& fieldset': { border: 'none' },
  '& .MuiSelect-select': {
    display: 'flex',
    alignItems: 'center',
    height: '40px !important',
    minHeight: 'unset !important',
    boxSizing: 'border-box',
    py: '0 !important',
    pl: '12px !important',
    pr: '34px !important',
    color: 'text.primary',
    lineHeight: 1.25,
  },
  '& .MuiSelect-select .MuiTypography-root': { color: 'text.primary' },
} as const

// Strong code-generation models to surface first in the picker.
const RECOMMENDED_MODELS = [
  'claude-opus-4-5-20251101',
  'claude-sonnet-4-5-20250929',
]

export const AgentConfigForm: FC<{
  value: AgentConfigValue
  onChange: (patch: Partial<AgentConfigValue>) => void
  showReasoningEffort?: boolean
  disabled?: boolean
  subscriptionAvailability?: AgentSubscriptionAvailability
}> = ({ value, onChange, showReasoningEffort = false, disabled = false, subscriptionAvailability }) => {
  const { data: providers } = useHelixProviders()
  const isRuntimeEnabled = useIsCodeAgentRuntimeEnabled()
  const { data: claudeSubscriptions } = useClaudeSubscriptions()
  const { data: codexSubscriptions } = useCodexSubscriptions()
  const { data: antigravitySubscriptions } = useAntigravitySubscriptions()
  const catalogue = useCodeAgentModelCatalogue()
  // Warm the models cache for the currently-selected provider.
  useHelixModelsForProvider(value.provider, { enabled: !!value.provider })

  const hasClaudeSubscription = subscriptionAvailability?.claude
    ?? (claudeSubscriptions?.length ?? 0) > 0
  const hasCodexSubscription = subscriptionAvailability?.codex
    ?? (codexSubscriptions?.length ?? 0) > 0
  const hasAntigravitySubscription = subscriptionAvailability?.antigravity
    ?? (antigravitySubscriptions?.some((sub) => sub.status === 'active') ?? false)
  const hasAnthropicProvider = (providers ?? []).includes('anthropic')
  const hasOpenAIProvider = (providers ?? []).includes('openai')

  const isClaude = value.runtime === 'claude_code'
  const isCodex = value.runtime === 'codex_cli'
  const isAntigravity = value.runtime === 'antigravity_cli'
  const supportsSubscription = isClaude || isCodex || isAntigravity
  const supportsAPIKey = isClaude || isCodex
  const hasRuntimeSubscription = isClaude
    ? hasClaudeSubscription
    : isCodex
      ? hasCodexSubscription
      : isAntigravity
        ? hasAntigravitySubscription
        : false
  const subscriptionUnavailableForOrg = !!subscriptionAvailability
    && supportsSubscription
    && (isAntigravity || value.credentials === 'subscription')
    && !hasRuntimeSubscription
  const hasRuntimeAPIKey = isClaude ? hasAnthropicProvider : isCodex ? hasOpenAIProvider : false
  const apiKeyMode = !supportsSubscription || (supportsAPIKey && value.credentials === 'api_key')
  const effortValue = !value.reasoning_effort || value.reasoning_effort === 'none' ? 'default' : value.reasoning_effort
  const effortOptions = getCodeAgentEffortOptions(value.runtime)
  const canConfigureEffort = showReasoningEffort

  const onEffort = (effort: string) => {
    onChange({ reasoning_effort: effort === 'default' ? 'none' : effort })
  }

  const onRuntime = (v: string) => {
    const patch: Partial<AgentConfigValue> = { runtime: v }
    if (v === 'claude_code' && value.credentials === 'subscription') {
      patch.model = catalogue.defaultClaudeModel
    } else if (v === 'codex_cli' && value.credentials === 'subscription') {
      patch.model = catalogue.defaultCodexModel
    } else if (v === 'antigravity_cli') {
      patch.credentials = 'subscription'
      patch.provider = ''
      patch.model = catalogue.defaultAntigravityModel
    }
    // Runtimes without subscription support are always API-key routed; keep the stored value
    // consistent with what the server coerces to.
    if (v !== 'claude_code' && v !== 'codex_cli' && v !== 'antigravity_cli' && value.credentials !== 'api_key') {
      patch.credentials = 'api_key'
    }
    onChange(patch)
  }

  const onCredentials = (credentials: string) => {
    const patch: Partial<AgentConfigValue> = { credentials }
    if (credentials === 'subscription') {
      patch.provider = ''
      patch.model = isClaude
        ? catalogue.defaultClaudeModel
        : isCodex
          ? catalogue.defaultCodexModel
          : catalogue.defaultAntigravityModel
    } else if (value.credentials === 'subscription') {
      patch.model = ''
    }
    onChange(patch)
  }

  const selectedAntigravityModel = (!value.model || value.model === 'antigravity-default')
    ? catalogue.defaultAntigravityModel
    : value.model

  return (
    <Stack spacing={2}>
      <Box>
        <Typography variant="caption" color="text.secondary" sx={{ display: 'block', mb: 0.75, fontWeight: 500 }}>
          Runtime
        </Typography>
        <FormControl fullWidth size="small" variant="outlined">
          <Select
            variant="outlined"
            IconComponent={SelectChevron}
            value={value.runtime}
            onChange={(e) => onRuntime(e.target.value)}
            disabled={disabled}
            sx={outlinedSelectSx}
            renderValue={(runtime) => (
              <AgentHarness runtime={runtime} variant="long" size={16} />
            )}
          >
            {codeAgentRuntimeMenuItems({ isEnabled: isRuntimeEnabled, current: value.runtime })}
          </Select>
        </FormControl>
      </Box>

      {supportsSubscription && (
        <Box>
          <Typography variant="caption" color="text.secondary" sx={{ display: 'block', mb: 0.75, fontWeight: 500 }}>
            Credentials
          </Typography>
          {!supportsAPIKey ? (
            <Box
              sx={{
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                gap: 1,
                px: '12px',
                height: 40,
                boxSizing: 'border-box',
                borderRadius: 1,
                bgcolor: (theme) => theme.palette.mode === 'dark' ? 'rgba(255,255,255,0.03)' : 'rgba(0,0,0,0.03)',
                border: '1px solid',
                borderColor: (theme) => theme.palette.mode === 'dark' ? 'rgba(255,255,255,0.07)' : 'rgba(0,0,0,0.08)',
              }}
            >
              <Typography variant="body2">Google subscription</Typography>
              <Box sx={{ display: 'inline-flex', alignItems: 'center', gap: 0.5, flexShrink: 0 }}>
                {hasRuntimeSubscription ? (
                  <>
                    <CheckCircleIcon sx={{ fontSize: 15, color: 'success.main' }} />
                    <Typography variant="caption" color="text.secondary">Connected</Typography>
                  </>
                ) : (
                  <Typography variant="caption" color="text.secondary">
                    {subscriptionAvailability ? 'Not available' : 'Not connected'}
                  </Typography>
                )}
              </Box>
            </Box>
          ) : (
            <FormControl>
              <RadioGroup value={value.credentials} onChange={(e) => onCredentials(e.target.value)}>
                <FormControlLabel
                  value="subscription"
                  control={<Radio size="small" />}
                  disabled={disabled || !hasRuntimeSubscription}
                  label={
                    <Box sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
                      <Typography variant="body2">
                        {isClaude ? 'Claude Subscription' : 'ChatGPT Subscription'}
                      </Typography>
                      {hasRuntimeSubscription ? (
                        <CheckCircleIcon sx={{ fontSize: 14, color: 'success.main' }} />
                      ) : (
                        <Typography variant="caption" color="text.secondary">
                          {subscriptionAvailability ? '(not available for this organization)' : '(not connected)'}
                        </Typography>
                      )}
                    </Box>
                  }
                />
                <FormControlLabel
                  value="api_key"
                  control={<Radio size="small" />}
                  disabled={disabled || !hasRuntimeAPIKey}
                  label={
                    <Box sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
                      <Typography variant="body2">{isClaude ? 'Anthropic API Key' : 'OpenAI API Key'}</Typography>
                      {hasRuntimeAPIKey ? (
                        <CheckCircleIcon sx={{ fontSize: 14, color: 'success.main' }} />
                      ) : (
                        <Typography variant="caption" color="text.secondary">(not configured)</Typography>
                      )}
                    </Box>
                  }
                />
              </RadioGroup>
            </FormControl>
          )}
          {subscriptionUnavailableForOrg && (
            <Alert severity="warning" sx={{ mt: 1 }}>
              This subscription is not available for this organization. Enable it under Organization Settings &gt; Providers.
            </Alert>
          )}
        </Box>
      )}

      {apiKeyMode ? (
        <Stack spacing={2}>
          <Box sx={{ width: '100%', minWidth: 0 }}>
            <Typography variant="caption" color="text.secondary" sx={{ display: 'block', mb: 0.75, fontWeight: 500 }}>
              Model
            </Typography>
            <AdvancedModelPicker
              recommendedModels={RECOMMENDED_MODELS}
              hint="Select the default agent model"
              selectedProvider={value.provider}
              selectedModelId={value.model}
              disabled={disabled}
              onSelectModel={(prov, modelId) => {
                if (!disabled) onChange({ provider: prov, model: modelId })
              }}
              currentType="text"
              displayMode="short"
              buttonProps={{ fullWidth: true }}
            />
          </Box>
          {canConfigureEffort && (
            <CodeAgentEffortSelect options={effortOptions} value={effortValue} onChange={onEffort} disabled={disabled} fullWidth />
          )}
        </Stack>
      ) : hasRuntimeSubscription ? (
        isCodex ? (
          <Stack spacing={2}>
            <Box sx={{ width: '100%', minWidth: 0 }}>
              <Typography variant="caption" color="text.secondary" sx={{ display: 'block', mb: 0.75, fontWeight: 500 }}>Model</Typography>
              <FormControl fullWidth size="small" variant="outlined">
                <Select
                  variant="outlined"
                  IconComponent={SelectChevron}
                  value={value.model || catalogue.defaultCodexModel}
                  onChange={(event) => onChange({ model: event.target.value })}
                  disabled={disabled}
                  sx={outlinedSelectSx}
                >
                  {catalogue.codexModels.map((supportedModel) => (
                    <MenuItem key={supportedModel.id} value={supportedModel.id}>
                      <Typography variant="body2">{supportedModel.label}</Typography>
                    </MenuItem>
                  ))}
                </Select>
              </FormControl>
            </Box>
            {canConfigureEffort && (
              <CodeAgentEffortSelect options={effortOptions} value={effortValue} onChange={onEffort} disabled={disabled} fullWidth />
            )}
          </Stack>
        ) : isClaude ? (
          <Stack spacing={2}>
            <Box sx={{ width: '100%', minWidth: 0 }}>
              <Typography variant="caption" color="text.secondary" sx={{ display: 'block', mb: 0.75, fontWeight: 500 }}>Model</Typography>
              <FormControl fullWidth size="small" variant="outlined">
                <Select
                  variant="outlined"
                  IconComponent={SelectChevron}
                  value={value.model || catalogue.defaultClaudeModel}
                  onChange={(event) => onChange({ model: event.target.value })}
                  disabled={disabled}
                  sx={outlinedSelectSx}
                >
                  {catalogue.claudeModels.map((supportedModel) => (
                    <MenuItem key={supportedModel.id} value={supportedModel.id}>
                      <Typography variant="body2">{supportedModel.label}</Typography>
                    </MenuItem>
                  ))}
                </Select>
              </FormControl>
            </Box>
            {canConfigureEffort && (
              <CodeAgentEffortSelect options={effortOptions} value={effortValue} onChange={onEffort} disabled={disabled} fullWidth />
            )}
          </Stack>
        ) : isAntigravity && catalogue.antigravityModels.length > 0 ? (
          <Stack spacing={2}>
            <Box sx={{ width: '100%', minWidth: 0 }}>
              <Typography variant="caption" color="text.secondary" sx={{ display: 'block', mb: 0.75, fontWeight: 500 }}>Model</Typography>
              <FormControl fullWidth size="small" variant="outlined">
                <Select
                  variant="outlined"
                  IconComponent={SelectChevron}
                  value={selectedAntigravityModel}
                  onChange={(event) => onChange({ model: event.target.value, credentials: 'subscription', provider: '' })}
                  disabled={disabled}
                  sx={outlinedSelectSx}
                >
                  {catalogue.antigravityModels.map((supportedModel) => (
                    <MenuItem key={supportedModel.id} value={supportedModel.id}>
                      <Typography variant="body2">{supportedModel.label}</Typography>
                    </MenuItem>
                  ))}
                </Select>
              </FormControl>
            </Box>
            {canConfigureEffort && (
              <CodeAgentEffortSelect options={effortOptions} value={effortValue} onChange={onEffort} disabled={disabled} fullWidth />
            )}
          </Stack>
        ) : (
          <Stack spacing={2}>
            <Typography variant="caption" color="text.secondary">Uses the connected subscription.</Typography>
            {canConfigureEffort && (
              <CodeAgentEffortSelect options={effortOptions} value={effortValue} onChange={onEffort} disabled={disabled} fullWidth />
            )}
          </Stack>
        )
      ) : null}
    </Stack>
  )
}

export default AgentConfigForm
