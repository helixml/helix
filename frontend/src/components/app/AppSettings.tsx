import React, { useState, useEffect, FC, ReactNode, useRef, useMemo } from 'react'
import Box from '@mui/material/Box'
import Checkbox from '@mui/material/Checkbox'
import FormControlLabel from '@mui/material/FormControlLabel'
import FormGroup from '@mui/material/FormGroup'
import TextField from '@mui/material/TextField'
import Tooltip from '@mui/material/Tooltip'
import Switch from '@mui/material/Switch'
import Select from '@mui/material/Select'
import MenuItem from '@mui/material/MenuItem'
import Slider from '@mui/material/Slider'
import FormControl from '@mui/material/FormControl'
import Typography from '@mui/material/Typography'
import Stack from '@mui/material/Stack'
import Link from '@mui/material/Link'
import Button from '@mui/material/Button'
import Radio from '@mui/material/Radio'
import RadioGroup from '@mui/material/RadioGroup'
import Alert from '@mui/material/Alert'
import ArrowDropDownIcon from '@mui/icons-material/ArrowDropDown'
import CheckCircleIcon from '@mui/icons-material/CheckCircle'
import Menu from '@mui/material/Menu'

import { useQuery } from '@tanstack/react-query'

import {
  IAppFlatState,
  IAgentType,
  IExternalAgentConfig,
  AGENT_TYPE_HELIX_AGENT,
  AGENT_TYPE_ZED_EXTERNAL,
} from '../../types'

import * as api from '../../api/api'


import useApi from '../../hooks/useApi'
import useDebouncedCallback from '../../hooks/useDebouncedCallback'
import { AdvancedModelPicker } from '../create/AdvancedModelPicker'
import { AgentTypeSelector } from '../agent'
import AgentHarness from '../agent/AgentHarness'
import { codeAgentRuntimeMenuItems } from '../agent/codeAgentRuntimeMenuItems'
import { useIsCodeAgentRuntimeEnabled } from '../../services/codeAgentHarnessesService'
import { useCodeAgentModelCatalogue } from '../../hooks/useCodeAgentModelCatalogue'
import CodeAgentEffortSelect, { getCodeAgentEffortOptions } from '../agent/CodeAgentEffortSelect'
import GooseRecipesEditor from './GooseRecipesEditor'
import Divider from '@mui/material/Divider'
import { useListProviders } from '../../services/providersService'
import { useClaudeSubscriptions } from '../account/ClaudeSubscriptionConnect'
import { formatClaudeAccountDetail } from '../account/claudeSubscriptionUtils'
import SubscriptionIdentity from '../account/SubscriptionIdentity'
import { useCodexSubscriptions } from '../../services/codexSubscriptionsService'
import { useAntigravitySubscriptions } from '../../services/antigravitySubscriptionsService'
import useRouter from '../../hooks/useRouter'
import { useGetOrgByName } from '../../services/orgService'
import MonacoEditor from '../widgets/MonacoEditor'

// Recommended models configuration
const RECOMMENDED_MODELS = {
  // Tool use required, reasoning and tool calling, must be strong model for complex tasks
  reasoning: [
    'o3-mini',
    'o4-mini',
    'Qwen/Qwen2.5-72B-Instruct-Turbo',
    'Qwen/Qwen3-235B-A22B-fp8-tput',
  ],
  // Tool use required, planning next actions using skills
  generation: [
    'gpt-4o',
    'gpt-4o-mini',
    'Qwen/Qwen3-235B-A22B-fp8-tput',
    'meta-llama/Llama-4-Scout-17B-16E-Instruct',
    'meta-llama/Llama-4-Maverick-17B-128E-Instruct-FP8'
  ],
  // No tool use required but might be useful
  smallReasoning: [
    'o3-mini',
    'o4-mini',
    'gpt-4o-mini',
    'gpt-4o',
    'Qwen/Qwen2.5-72B-Instruct-Turbo',
    'Qwen/Qwen2.5-7B-Instruct-Turbo',
  ],
  // No tool use required, can be any text generation model
  smallGeneration: ['gpt-4o', 'gpt-4o-mini', 'Qwen/Qwen2.5-7B-Instruct-Turbo', 'openai/gpt-oss-20b'],
  // Zed external agent - strong code generation models
  zedExternal: [
    // Anthropic
    'claude-opus-4-5-20251101',
    'claude-sonnet-4-5-20250929',
    'claude-haiku-4-5-20251001',
    // OpenAI
    'openai/gpt-5.1-codex',
    'openai/gpt-oss-120b',
    // Google Gemini
    'gemini-2.5-pro',
    'gemini-2.5-flash',
    // Zhipu GLM
    'glm-4.6',
    // Qwen (Coder + Large)
    'Qwen/Qwen3-Coder-480B-A35B-Instruct',
    'Qwen/Qwen3-Coder-30B-A3B-Instruct',
    'Qwen/Qwen3-235B-A22B-fp8-tput',
  ]
};

interface AppSettingsProps {
  id: string,
  app: IAppFlatState,
  // Partial — every call site sends only the fields that actually changed.
  // mergeFlatStateIntoApp ignores `undefined`, so omitted fields are
  // preserved on the persisted assistant config (the bug this fix was
  // written to address: full-state sends were clobbering hidden fields).
  onUpdate: (updates: Partial<IAppFlatState>) => Promise<void>,
  readOnly?: boolean,
  showErrors?: boolean,
  isAdmin?: boolean,
  section: 'general' | 'runtime',
  hideAgentType?: boolean,
  generalAside?: React.ReactNode,
  focusedExternal?: boolean,
  externalRuntimeView?: 'all' | 'configuration' | 'desktop',
  embedded?: boolean,
}

const DEFAULT_SYSTEM_PROMPT = `You are a helpful AI assistant called Helix. Today is {{ .LocalDate }}, local time is {{ .LocalTime }}.`

// Define default values.
// If you are updating these, also update
// 'func setAppDefaults(apps ...*types.App)' in api/pkg/store/store_apps.go
const DEFAULT_VALUES = {
  system_prompt: DEFAULT_SYSTEM_PROMPT,
  context_limit: 0,
  temperature: 0.1,
  frequency_penalty: 0,
  presence_penalty: 0,
  top_p: 1,
  max_tokens: 0,
  reasoning_effort: 'medium',
  max_iterations: 10,
} as const

// Add BarsIcon component
const BarsIcon = ({ effort }: { effort: string }) => {
  const getBars = () => {
    switch (effort) {
      case 'none':
        return (
          <Box sx={{ display: 'flex', alignItems: 'flex-end', height: 16, gap: 0.5 }}>
            <Box sx={{ width: 2, height: 4, bgcolor: 'text.secondary' }} />
          </Box>
        )
      case 'low':
        return (
          <Box sx={{ display: 'flex', alignItems: 'flex-end', height: 16, gap: 0.5 }}>
            <Box sx={{ width: 2, height: 8, bgcolor: 'info.main' }} />
          </Box>
        )
      case 'medium':
        return (
          <Box sx={{ display: 'flex', alignItems: 'flex-end', height: 16, gap: 0.5 }}>
            <Box sx={{ width: 2, height: 8, bgcolor: 'success.main' }} />
            <Box sx={{ width: 2, height: 12, bgcolor: 'success.main' }} />
          </Box>
        )
      case 'high':
        return (
          <Box sx={{ display: 'flex', alignItems: 'flex-end', height: 16, gap: 0.5 }}>
            <Box sx={{ width: 2, height: 8, bgcolor: 'error.main' }} />
            <Box sx={{ width: 2, height: 12, bgcolor: 'error.main' }} />
            <Box sx={{ width: 2, height: 16, bgcolor: 'error.main' }} />
          </Box>
        )
      default:
        return null
    }
  }

  // Add a fixed width and center the bars
  return (
    <Box sx={{ width: 32, display: 'flex', justifyContent: 'center', alignItems: 'center' }}>
      {getBars()}
    </Box>
  )
}

// Caption next to the Claude Subscription radio: the Claude account the token
// authenticates as (its plan and rate-limit tier) — the identity that gets
// billed. Same shared formatter as the account-settings pills; falls back to
// the Helix user/org that connected the subscription when the Claude account
// is unknown.
function formatSubscriptionOwner(
  status: api.ServerAppClaudeSubscriptionStatus | undefined
): ReactNode {
  if (!status?.connected) return null
  return (
    <SubscriptionIdentity
      email={status.claude_account_email}
      fallback={status.claude_account_name || status.subscription_owner_name}
      detail={formatClaudeAccountDetail({
        plan: status.subscription_type,
        tier: status.subscription_rate_limit_tier,
      })}
      ariaLabel="Claude account email"
    />
  )
}

type AppCodeAgentRuntime = 'zed_agent' | 'qwen_code' | 'claude_code' | 'gemini_cli' | 'codex_cli' | 'antigravity_cli' | 'goose_code' | 'opencode' | 'deepseek_harness'

export interface AppRuntimeSwitchPatch {
  code_agent_runtime: AppCodeAgentRuntime
  code_agent_credential_type?: 'subscription' | 'api_key'
  provider?: string
  model?: string
}

export function buildAppRuntimeSwitchPatch(
  newRuntime: AppCodeAgentRuntime,
  current: {
    credentialType: 'subscription' | 'api_key'
    provider: string
    model: string
  },
  catalogue: {
    antigravityModels: ReadonlyArray<{ id: string }>
    defaultAntigravityModel: string
    codexModels: ReadonlyArray<{ id: string }>
    defaultCodexModel: string
    claudeModels: ReadonlyArray<{ id: string }>
  },
): AppRuntimeSwitchPatch {
  if (newRuntime === 'antigravity_cli') {
    const validAntigravityModel = catalogue.antigravityModels.some((m) => m.id === current.model)
    return {
      code_agent_runtime: newRuntime,
      code_agent_credential_type: 'subscription',
      provider: '',
      model: validAntigravityModel ? current.model : catalogue.defaultAntigravityModel,
    }
  }
  if (newRuntime === 'codex_cli') {
    if (current.credentialType === 'subscription') {
      const validCodexModel = catalogue.codexModels.some((m) => m.id === current.model)
      return {
        code_agent_runtime: newRuntime,
        code_agent_credential_type: 'subscription',
        provider: '',
        model: validCodexModel ? current.model : catalogue.defaultCodexModel,
      }
    }
    return { code_agent_runtime: newRuntime }
  }
  if (newRuntime === 'claude_code') {
    return { code_agent_runtime: newRuntime }
  }
  // Non-subscription runtimes always require API-key credentials; clear any
  // leftover subscription credentials and subscription-only model selection.
  if (current.credentialType === 'subscription') {
    return {
      code_agent_runtime: newRuntime,
      code_agent_credential_type: 'api_key',
      provider: '',
      model: '',
    }
  }
  return { code_agent_runtime: newRuntime }
}

const AppSettings: FC<AppSettingsProps> = ({
  id,
  app,
  onUpdate,
  readOnly = false,
  showErrors = true,
  isAdmin = false,
  section,
  hideAgentType = false,
  generalAside,
  focusedExternal = false,
  externalRuntimeView = 'all',
  embedded = false,
}) => {
  const isRuntimeEnabled = useIsCodeAgentRuntimeEnabled()
  // State for form fields
  const [name, setName] = useState(app.name || '')
  const [system_prompt, setSystemPrompt] = useState(app.system_prompt || '')
  const [global, setGlobal] = useState(app.global || false)
  const [model, setModel] = useState(app.model || '')
  const [provider, setProvider] = useState(app.provider || '')

  // Agent mode settings
  const [agent_mode, setAgentMode] = useState(app.agent_mode || false)
  const [memory, setMemory] = useState(app.memory || false)
  const [max_iterations, setMaxIterations] = useState(app.max_iterations ?? DEFAULT_VALUES.max_iterations)

  // Agent type settings — auto-migrate helix_basic to helix_agent
  const migratedAgentType = (app.default_agent_type === 'helix_basic' || !app.default_agent_type) ? AGENT_TYPE_HELIX_AGENT : app.default_agent_type
  const [default_agent_type, setDefaultAgentType] = useState<IAgentType>(migratedAgentType)
  const [external_agent_config, setExternalAgentConfig] = useState<IExternalAgentConfig>(app.external_agent_config || {})
  const [reasoning_model, setReasoningModel] = useState(app.reasoning_model || '')
  const [reasoning_model_provider, setReasoningModelProvider] = useState(app.reasoning_model_provider || '')
  const [reasoning_model_effort, setReasoningModelEffort] = useState(app.reasoning_model_effort || 'none')
  const [generation_model, setGenerationModel] = useState(app.generation_model || '')
  const [generation_model_provider, setGenerationModelProvider] = useState(app.generation_model_provider || '')
  const [code_agent_runtime, setCodeAgentRuntime] = useState<'zed_agent' | 'qwen_code' | 'claude_code' | 'gemini_cli' | 'codex_cli' | 'antigravity_cli' | 'goose_code' | 'opencode' | 'deepseek_harness'>(app.code_agent_runtime || 'zed_agent')
  // External agent display settings
  const [resolution, setResolution] = useState<'1080p' | '4k' | '5k'>(app.external_agent_config?.resolution as '1080p' | '4k' | '5k' || '1080p')
  const [desktopType, setDesktopType] = useState<'ubuntu' | 'sway'>(app.external_agent_config?.desktop_type as 'ubuntu' | 'sway' || 'ubuntu')
  const [zoomLevel, setZoomLevel] = useState<number>(app.external_agent_config?.zoom_level || ((app.external_agent_config?.resolution === '5k' || app.external_agent_config?.resolution === '4k') ? 200 : 100))
  const [refreshRate, setRefreshRate] = useState<number>(app.external_agent_config?.display_refresh_rate || 60)
  const [small_reasoning_model, setSmallReasoningModel] = useState(app.small_reasoning_model || '')
  const [small_reasoning_model_provider, setSmallReasoningModelProvider] = useState(app.small_reasoning_model_provider || '')
  const [small_reasoning_model_effort, setSmallReasoningModelEffort] = useState(app.small_reasoning_model_effort || 'none')
  const [small_generation_model, setSmallGenerationModel] = useState(app.small_generation_model || '')
  const [small_generation_model_provider, setSmallGenerationModelProvider] = useState(app.small_generation_model_provider || '')

  // Claude Code mode: 'subscription' (OAuth) or 'api_key' (Anthropic provider)
  const [claudeCodeMode, setClaudeCodeMode] = useState<'subscription' | 'api_key'>(
    app.code_agent_credential_type === 'subscription' ? 'subscription' :
    app.code_agent_credential_type === 'api_key' ? 'api_key' :
    // Legacy: infer from generation_model_provider for apps created before this field existed
    app.generation_model_provider ? 'api_key' : 'subscription'
  )

  // Claude subscription model. Empty means the catalogue's top entry.
  const catalogue = useCodeAgentModelCatalogue()
  const [claudeSubscriptionPick, setClaudeSubscriptionModel] = useState(app.claude_subscription_model || '')
  const claudeSubscriptionModel = claudeSubscriptionPick || catalogue.defaultClaudeModel

  // Provider availability checks for Claude Code mode selector
  const router = useRouter()
  const orgName = router.params.org_id
  const { data: orgForProviders } = useGetOrgByName(orgName, orgName !== undefined)
  const { data: providerEndpoints = [] } = useListProviders({
    loadModels: false,
    orgId: orgForProviders?.id,
    enabled: true,
  })
  const { data: claudeSubscriptions } = useClaudeSubscriptions()
  const { data: codexSubscriptions } = useCodexSubscriptions()
  const hasCodexSubscription = (codexSubscriptions?.length ?? 0) > 0
  const { data: antigravitySubscriptions } = useAntigravitySubscriptions()
  const hasAntigravitySubscription = antigravitySubscriptions?.some((sub) => sub.status === 'active') ?? false

  // Whose Claude subscription actually authenticates this agent? Sessions use the
  // SESSION OWNER's subscription, not the editing user's. This endpoint resolves
  // the APP OWNER's subscription status (the likely session owner) so the callout
  // below can name the owner and warn when their subscription is missing/invalid —
  // fixing the false "connected ✓" that showed the editor's own subscription.
  const apiHookForClaude = useApi()
  const { data: ownerClaudeStatus } = useQuery({
    queryKey: ['app-claude-subscription-status', id],
    queryFn: async () => {
      const response = await apiHookForClaude.getApiClient().v1AgentsClaudeSubscriptionStatusDetail(id)
      return response.data
    },
    // Only meaningful for a saved Claude Code agent in subscription mode.
    enabled: !!id && code_agent_runtime === 'claude_code',
    staleTime: 30000,
  })
  // Fall back to the editor's own subscription list only until the owner-scoped
  // status resolves (or for brand-new unsaved apps with no id).
  const hasClaudeSubscription = ownerClaudeStatus !== undefined
    ? !!ownerClaudeStatus.connected
    : (claudeSubscriptions?.length ?? 0) > 0
  const ownerClaudeValid = ownerClaudeStatus !== undefined
    ? !!ownerClaudeStatus.valid
    : (claudeSubscriptions?.length ?? 0) > 0
  const claudeSubOwnerLabel = formatSubscriptionOwner(ownerClaudeStatus)
  const hasAnthropicProvider = providerEndpoints.some(ep => ep.name === 'anthropic')
  const hasOpenAIProvider = providerEndpoints.some(ep => ep.name === 'openai')

  // Advanced settings state. Defaults must match the useEffect re-init below
  // and DEFAULT_VALUES (which mirrors api/pkg/store/store_apps.go).
  // Use `??` so an explicitly persisted 0 (e.g. temperature: 0, top_p: 0)
  // isn't silently rewritten to the default — `||` would treat 0 as falsy.
  const [contextLimit, setContextLimit] = useState(app.context_limit ?? DEFAULT_VALUES.context_limit)
  const [frequencyPenalty, setFrequencyPenalty] = useState(app.frequency_penalty ?? DEFAULT_VALUES.frequency_penalty)
  const [maxTokens, setMaxTokens] = useState(app.max_tokens ?? DEFAULT_VALUES.max_tokens)
  const [presencePenalty, setPresencePenalty] = useState(app.presence_penalty ?? DEFAULT_VALUES.presence_penalty)
  const [reasoningEffort, setReasoningEffort] = useState(app.reasoning_effort ?? DEFAULT_VALUES.reasoning_effort)
  const [temperature, setTemperature] = useState(app.temperature ?? DEFAULT_VALUES.temperature)
  const [topP, setTopP] = useState(app.top_p ?? DEFAULT_VALUES.top_p)
  const codeAgentEffort = reasoningEffort === '' || reasoningEffort === 'none' ? 'default' : reasoningEffort
  const codeAgentEffortOptions = getCodeAgentEffortOptions(code_agent_runtime)

  // Track if component has been initialized
  const isInitialized = useRef(false)

  // Query sandboxes to determine which desktop types are available
  const apiHook = useApi()
  const { data: sandboxDesktopTypes } = useQuery({
    queryKey: ['sandbox-desktop-types'],
    queryFn: async () => {
      const response = await apiHook.getApiClient().v1SandboxDesktopTypesList()
      return response.data
    },
    staleTime: 60000,
  })

  const availableDesktopTypes = useMemo(() => {
    const types = new Set<string>(sandboxDesktopTypes ?? [])
    // Always include ubuntu as it's the default
    types.add('ubuntu')
    return types
  }, [sandboxDesktopTypes])

  // Update local state ONLY on initial mount, not when app prop changes
  useEffect(() => {
    // Only initialize values if not already initialized
    if (!isInitialized.current) {
      setName(app.name || '')
      setSystemPrompt(app.system_prompt || DEFAULT_SYSTEM_PROMPT)
      setGlobal(app.global || false)
      setModel(app.model || '')
      // Agent configuration
      setAgentMode(app.agent_mode || false)
      setDefaultAgentType((app.default_agent_type === 'helix_basic' || !app.default_agent_type) ? AGENT_TYPE_HELIX_AGENT : app.default_agent_type)
      setExternalAgentConfig(app.external_agent_config || {})
      // Reasoning configuration
      setReasoningModel(app.reasoning_model || '')
      setReasoningModelProvider(app.reasoning_model_provider || '')

      setGenerationModel(app.generation_model || '')
      setGenerationModelProvider(app.generation_model_provider || '')
      setCodeAgentRuntime(app.code_agent_runtime || 'zed_agent')
      // Default to api_key when the field is unset. The previous fallback
      // (`generation_model_provider ? 'api_key' : 'subscription'`) flipped a
      // freshly-created zed_agent assistant to subscription mode, which then
      // strips the Helix-routed default_model and leaves the dev container
      // stuck at "Agent never connected" because start-zed-helix.sh waits for
      // the default_model key before launching Zed. Subscription is opt-in
      // (user must explicitly click the radio for a Claude Code agent).
      setClaudeCodeMode(
        app.code_agent_credential_type === 'subscription' ? 'subscription' : 'api_key'
      )
      setClaudeSubscriptionModel(app.claude_subscription_model || '')
      // External agent display settings
      setResolution(app.external_agent_config?.resolution as '1080p' | '4k' | '5k' || '1080p')
      setDesktopType(app.external_agent_config?.desktop_type as 'ubuntu' | 'sway' || 'ubuntu')
      setZoomLevel(app.external_agent_config?.zoom_level || (app.external_agent_config?.resolution === '4k' ? 200 : 100))
      setRefreshRate(app.external_agent_config?.display_refresh_rate || 60)

      setSmallReasoningModel(app.small_reasoning_model || '')
      setSmallReasoningModelProvider(app.small_reasoning_model_provider || '')

      setSmallGenerationModel(app.small_generation_model || '')
      setSmallGenerationModelProvider(app.small_generation_model_provider || '')

      setProvider(app.provider || '')
      setContextLimit(app.context_limit ?? DEFAULT_VALUES.context_limit)
      setFrequencyPenalty(app.frequency_penalty ?? DEFAULT_VALUES.frequency_penalty)
      setMaxTokens(app.max_tokens ?? DEFAULT_VALUES.max_tokens)
      setPresencePenalty(app.presence_penalty ?? DEFAULT_VALUES.presence_penalty)
      setReasoningEffort(app.reasoning_effort ?? DEFAULT_VALUES.reasoning_effort)
      setTemperature(app.temperature ?? DEFAULT_VALUES.temperature)
      setTopP(app.top_p ?? DEFAULT_VALUES.top_p)
      setMaxIterations(app.max_iterations ?? DEFAULT_VALUES.max_iterations)

      // Mark as initialized
      isInitialized.current = true
    }
  }, [app]) // Still depend on app, but we'll only use it for initialization

  // Auto-migrate helix_basic agents to helix_agent on first load
  useEffect(() => {
    if (app.default_agent_type === 'helix_basic') {
      onUpdate({ default_agent_type: AGENT_TYPE_HELIX_AGENT })
    }
  }, []) // eslint-disable-line react-hooks/exhaustive-deps

  // Map UI field names to IAppFlatState keys. Keep this small — only the
  // fields actually edited via the debounced text/number inputs.
  const ADVANCED_FIELD_MAP = {
    contextLimit: 'context_limit',
    frequencyPenalty: 'frequency_penalty',
    maxTokens: 'max_tokens',
    presencePenalty: 'presence_penalty',
    reasoningEffort: 'reasoning_effort',
    temperature: 'temperature',
    topP: 'top_p',
    system_prompt: 'system_prompt',
    maxIterations: 'max_iterations',
  } as const satisfies Record<string, keyof IAppFlatState>

  type AdvancedField = keyof typeof ADVANCED_FIELD_MAP

  // Debounced save: send ONLY the field that changed. mergeFlatStateIntoApp in
  // useApp ignores fields that are undefined, so partial updates are safe and
  // can't clobber unrelated values with stale local state.
  const debouncedUpdate = useDebouncedCallback((field: AdvancedField, value: number | string) => {
    const flatField = ADVANCED_FIELD_MAP[field]
    onUpdate({ [flatField]: value })
  }, 300)

  // Handle checkbox changes - these update immediately since they're not typing events.
  // Send only the changed field; mergeFlatStateIntoApp leaves everything else alone.
  const handleCheckboxChange = (field: 'global' | 'agent_mode', value: boolean) => {
    if (field === 'global') {
      setGlobal(value)
    } else if (field === 'agent_mode') {
      setAgentMode(value)
    }
    onUpdate({ [field]: value })
  }

  // Handle agent type changes
  const handleAgentTypeChange = (agentType: IAgentType, config?: IExternalAgentConfig) => {
    setDefaultAgentType(agentType)
    if (config !== undefined) {
      setExternalAgentConfig(config)
    }
    const updates: Partial<IAppFlatState> = { default_agent_type: agentType }
    if (config !== undefined) {
      updates.external_agent_config = config
    }
    // The reasoning/generation quartet only applies to helix_agent. Clear it
    // when switching to an external runtime so stale helix_agent defaults
    // (e.g. gpt-4o) can't shadow the external agent's Model/Provider pick.
    if (agentType === AGENT_TYPE_ZED_EXTERNAL) {
      updates.reasoning_model = ''
      updates.reasoning_model_provider = ''
      updates.reasoning_model_effort = ''
      updates.generation_model = ''
      updates.generation_model_provider = ''
      updates.small_reasoning_model = ''
      updates.small_reasoning_model_provider = ''
      updates.small_reasoning_model_effort = ''
      updates.small_generation_model = ''
      updates.small_generation_model_provider = ''
    }
    onUpdate(updates)
  }

  const handleModelChange = (provider: string, model: string) => {
    setModel(model)
    setProvider(provider)
    onUpdate({ model, provider })
  }

  // Helper function to check if a value matches its default
  const isDefault = (field: keyof typeof DEFAULT_VALUES, value: number | string) => {
    return DEFAULT_VALUES[field] === value
  }

  // Helper function to create reset link
  const ResetLink = ({ field, value, onClick }: { field: keyof typeof DEFAULT_VALUES, value: number | string, onClick: () => void }) => {
    if (isDefault(field, value)) {
      return <Typography component="span" color="text.secondary" sx={{ ml: 1, fontSize: '0.875rem' }}>(Default)</Typography>
    }
    return (
      <Link
        component="button"
        variant="body2"
        onClick={onClick}
        sx={{ ml: 1, fontSize: '0.875rem' }}
      >
        (Reset to default)
      </Link>
    )
  }

  // Reset handlers for each field
  const handleReset = (field: keyof typeof DEFAULT_VALUES) => {
    const value = DEFAULT_VALUES[field]
    switch(field) {
      case 'context_limit':
        setContextLimit(value as number)
        debouncedUpdate('contextLimit', value as number)
        break
      case 'temperature':
        setTemperature(value as number)
        debouncedUpdate('temperature', value as number)
        break
      case 'frequency_penalty':
        setFrequencyPenalty(value as number)
        debouncedUpdate('frequencyPenalty', value as number)
        break
      case 'presence_penalty':
        setPresencePenalty(value as number)
        debouncedUpdate('presencePenalty', value as number)
        break
      case 'top_p':
        setTopP(value as number)
        debouncedUpdate('topP', value as number)
        break
      case 'max_tokens':
        setMaxTokens(value as number)
        debouncedUpdate('maxTokens', value as number)
        break
      case 'reasoning_effort':
        setReasoningEffort(value as string)
        debouncedUpdate('reasoningEffort', value as string)
        break
      case 'system_prompt':
        setSystemPrompt(value as string)
        debouncedUpdate('system_prompt', value as string)
        break
      case 'max_iterations':
        setMaxIterations(value as number)
        debouncedUpdate('maxIterations', value as number)
        break
    }
  }

  const [mainEffortMenuAnchor, setMainEffortMenuAnchor] = useState<null | HTMLElement>(null);
  const [smallEffortMenuAnchor, setSmallEffortMenuAnchor] = useState<null | HTMLElement>(null);

  const handleMainEffortClick = (event: React.MouseEvent<HTMLElement>) => {
    setMainEffortMenuAnchor(event.currentTarget);
  };

  const handleSmallEffortClick = (event: React.MouseEvent<HTMLElement>) => {
    setSmallEffortMenuAnchor(event.currentTarget);
  };

  const handleMainEffortClose = () => {
    setMainEffortMenuAnchor(null);
  };

  const handleSmallEffortClose = () => {
    setSmallEffortMenuAnchor(null);
  };

  const handleEffortSelect = (effort: string, isMain: boolean) => {
    if (isMain) {
      setReasoningModelEffort(effort);
      onUpdate({ reasoning_model_effort: effort });
      handleMainEffortClose();
    } else {
      setSmallReasoningModelEffort(effort);
      onUpdate({ small_reasoning_model_effort: effort });
      handleSmallEffortClose();
    }
  };

  const getEffortTooltip = (effort: string) => {
    switch (effort) {
      case 'none':
        return 'Reasoning disabled - no additional reasoning steps will be performed';
      case 'low':
        return 'Low effort - minimal reasoning steps, faster responses but may be less thorough';
      case 'medium':
        return 'Medium effort - balanced reasoning steps, good balance of speed and thoroughness';
      case 'high':
        return 'High effort - extensive reasoning steps, most thorough but may be slower';
      default:
        return '';
    }
  };

  return (
    <Box sx={{ mt: embedded ? 0 : 2, mr: embedded ? 0 : 2 }}>
      {section === 'general' && (
      <Box sx={{ mb: embedded ? 0 : 3 }}>
        {!embedded && (<>
        <Typography variant="h5" sx={{ mb: focusedExternal ? 0.5 : 3 }}>
          {focusedExternal ? 'Basics' : 'General'}
        </Typography>
        {focusedExternal && (
          <Typography variant="body2" color="text.secondary" sx={{ mb: 3 }}>
            The name used to identify this agent across the organization.
          </Typography>
        )}
        </>)}
        <Stack direction={{ xs: 'column', sm: 'row' }} spacing={3} alignItems="flex-start" sx={{ mb: focusedExternal ? 0 : 3 }}>
          <TextField
            id="app-name"
            name="app-name"
            label="Agent name"
            value={name}
            error={showErrors && !name}
            helperText="Use a name that makes this agent easy to identify."
            disabled={readOnly}
            onChange={(event) => setName(event.target.value)}
            onBlur={() => {
              if (name !== app.name) void onUpdate({ name })
            }}
            fullWidth
            sx={{ flex: '1 1 0', minWidth: 0 }}
          />
          {generalAside && (
            <Box
              sx={{
                flex: '1 1 0',
                minWidth: 0,
                display: 'flex',
                justifyContent: 'flex-end',
                mt: { xs: 0, sm: -1 },
              }}
            >
              {generalAside}
            </Box>
          )}
        </Stack>
        {!focusedExternal && (<>
        <Stack direction="row" alignItems="center">
          <Typography gutterBottom>System Instructions</Typography>
          <ResetLink field="system_prompt" value={system_prompt} onClick={() => handleReset('system_prompt')} />
        </Stack>
        <Typography variant="body2" color="text.secondary">

        </Typography>
        <Box sx={{ mb: 3, mt: 1 }}>
          <MonacoEditor
            value={system_prompt}
            onChange={(value: string) => {
              setSystemPrompt(value)
              debouncedUpdate('system_prompt', value)
            }}
            onSave={() => {
              debouncedUpdate.cancel()
              void onUpdate({ system_prompt })
            }}
            language="markdown"
            readOnly={readOnly}
            minHeight={240}
            maxHeight={600}
            autoHeight
            theme="helix-dark"
            options={{
              overviewRulerLanes: 0,
              overviewRulerBorder: false,
              hideCursorInOverviewRuler: true,
            }}
          />
          <Typography variant="caption" color="text.secondary" sx={{ mt: 0.5, display: 'block' }}>
            Markdown supported. Cmd/Ctrl+S saves immediately.
          </Typography>
        </Box>
        </>)}
      </Box>
      )}

      {section === 'runtime' && (
      <Box sx={{ mb: embedded ? 0 : 3 }}>
        {!embedded && (<>
        <Typography variant="h5" sx={{ mb: focusedExternal ? 0.5 : 3 }}>
          {focusedExternal && externalRuntimeView === 'desktop'
            ? 'Desktop configuration'
            : focusedExternal
              ? 'Provider and model'
              : 'Runtime'}
        </Typography>
        {focusedExternal && (
          <Typography variant="body2" color="text.secondary" sx={{ mb: 3 }}>
            {externalRuntimeView === 'desktop'
              ? 'Configure the desktop environment available to this agent.'
              : 'Choose the coding runtime, credentials, model, and reasoning effort.'}
          </Typography>
        )}
        </>)}

        {/* Agent Type Selection */}
      {!hideAgentType && (
      <Box sx={{ mb: 3 }}>
        <Typography variant="subtitle1" sx={{ mb: 2 }}>Agent Type</Typography>
        <AgentTypeSelector
          value={default_agent_type}
          onChange={handleAgentTypeChange}
          externalAgentConfig={external_agent_config}
          disabled={readOnly}
          size="small"
        />
      </Box>
      )}

      {/* External Agent Configuration */}
      {default_agent_type === AGENT_TYPE_ZED_EXTERNAL && (
        <Box sx={{ mb: embedded ? 0 : 3 }}>
          {/* Agent Runtime & Model - compact section */}
          <Stack spacing={2} sx={{ mb: externalRuntimeView === 'all' ? 3 : 0, display: externalRuntimeView === 'desktop' ? 'none' : undefined }}>
            <Box>
              <Typography variant="subtitle2" color="text.secondary" sx={{ mb: 1 }}>
                Agent Runtime
              </Typography>
              <FormControl fullWidth size="small">
                <Select
                  value={code_agent_runtime}
                  onChange={(e) => {
                    const newRuntime = e.target.value as AppCodeAgentRuntime;
                    const patch = buildAppRuntimeSwitchPatch(
                      newRuntime,
                      { credentialType: claudeCodeMode, provider, model },
                      catalogue,
                    );
                    setCodeAgentRuntime(newRuntime);
                    if (patch.code_agent_credential_type !== undefined) {
                      setClaudeCodeMode(patch.code_agent_credential_type);
                    }
                    if (patch.provider !== undefined) {
                      setProvider(patch.provider);
                    }
                    if (patch.model !== undefined) {
                      setModel(patch.model);
                    }
                    onUpdate(patch);
                  }}
                  disabled={readOnly}
                  renderValue={(runtime) => (
                    <AgentHarness runtime={runtime} variant="long" size={16} />
                  )}
                >
                  {codeAgentRuntimeMenuItems({ isEnabled: isRuntimeEnabled, current: code_agent_runtime })}
                </Select>
              </FormControl>
            </Box>

            {code_agent_runtime === 'claude_code' || code_agent_runtime === 'codex_cli' ? (
              <>
                <Box>
                  <Typography variant="subtitle2" color="text.secondary" sx={{ mb: 1 }}>
                    Credentials
                  </Typography>
                  <FormControl>
                    <RadioGroup
                      value={claudeCodeMode}
                      onChange={(e) => {
                        const mode = e.target.value as 'subscription' | 'api_key'
                        setClaudeCodeMode(mode)
                        if (mode === 'subscription') {
                          if (code_agent_runtime === 'claude_code') {
                            setGenerationModel('')
                            setGenerationModelProvider('')
                            onUpdate({
                              code_agent_credential_type: 'subscription',
                              generation_model: '',
                              generation_model_provider: '',
                            })
                          } else {
                            setProvider('')
                            const codexModel = model || catalogue.defaultCodexModel
                            setModel(codexModel)
                            onUpdate({ code_agent_credential_type: 'subscription', model: codexModel, provider: '' })
                          }
                        } else {
                          onUpdate({ code_agent_credential_type: 'api_key' })
                        }
                      }}
                    >
                      <FormControlLabel
                        value="subscription"
                        control={<Radio size="small" />}
                        disabled={readOnly || (code_agent_runtime === 'claude_code' ? !hasClaudeSubscription : !hasCodexSubscription)}
                        label={
                          <Box sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
                            <Typography variant="body2">
                              {code_agent_runtime === 'claude_code' ? 'Claude Subscription' : 'ChatGPT Subscription'}
                            </Typography>
                            {(code_agent_runtime === 'claude_code' ? hasClaudeSubscription : hasCodexSubscription) ? (
                              <CheckCircleIcon sx={{ fontSize: 14, color: 'success.main' }} />
                            ) : (
                              <Typography variant="caption" color="text.secondary">(not connected)</Typography>
                            )}
                            {code_agent_runtime === 'claude_code' && claudeSubOwnerLabel ? (
                              <Typography variant="caption" color="text.secondary">
                                {claudeSubOwnerLabel}
                              </Typography>
                            ) : null}
                          </Box>
                        }
                      />
                      <FormControlLabel
                        value="api_key"
                        control={<Radio size="small" />}
                        disabled={readOnly || (code_agent_runtime === 'claude_code' ? !hasAnthropicProvider : !hasOpenAIProvider)}
                        label={
                          <Box sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
                            <Typography variant="body2">
                              {code_agent_runtime === 'claude_code' ? 'Anthropic API Key' : 'OpenAI API Key'}
                            </Typography>
                            {(code_agent_runtime === 'claude_code' ? hasAnthropicProvider : hasOpenAIProvider) ? (
                              <CheckCircleIcon sx={{ fontSize: 14, color: 'success.main' }} />
                            ) : (
                              <Typography variant="caption" color="text.secondary">(not configured)</Typography>
                            )}
                          </Box>
                        }
                      />
                    </RadioGroup>
                  </FormControl>
                  {!(code_agent_runtime === 'claude_code' ? hasClaudeSubscription || hasAnthropicProvider : hasCodexSubscription || hasOpenAIProvider) && (
                    <Typography variant="caption" color="warning.main" sx={{ display: 'block', mt: 0.5 }}>
                      Connect a {code_agent_runtime === 'claude_code' ? 'Claude' : 'ChatGPT'} subscription or add an {code_agent_runtime === 'claude_code' ? 'Anthropic' : 'OpenAI'} API key in Settings &gt; Providers.
                    </Typography>
                  )}
                  {/* Whose subscription authenticates the agent? Sessions use the
                      session owner's subscription, not the editor's. */}
                  {code_agent_runtime === 'claude_code' && claudeCodeMode === 'subscription' && (
                    <Box sx={{ mt: 1 }}>
                      <Typography variant="caption" color="text.secondary" sx={{ display: 'block' }}>
                        Sessions from this agent authenticate with the <strong>session owner's</strong> connected
                        Claude subscription. If someone else runs this agent, their own subscription is used — not yours.
                      </Typography>
                      {ownerClaudeStatus !== undefined && !ownerClaudeStatus.is_current_user && (
                        ownerClaudeValid ? (
                          <Typography variant="caption" color="text.secondary" sx={{ display: 'block', mt: 0.5 }}>
                            This agent is owned by <strong>{ownerClaudeStatus.owner_name || ownerClaudeStatus.owner_id}</strong>,
                            who has an active Claude subscription connected.
                          </Typography>
                        ) : (
                          <Alert severity="warning" sx={{ mt: 0.5, py: 0 }}>
                            <strong>{ownerClaudeStatus.owner_name || ownerClaudeStatus.owner_id}</strong>{' '}
                            {ownerClaudeStatus.connected
                              ? `has a Claude subscription, but it isn't working${ownerClaudeStatus.last_error ? ` (${ownerClaudeStatus.last_error})` : ''}.`
                              : 'has no working Claude subscription connected.'}{' '}
                            The agent will fail to authenticate. Ask them to reconnect it, or use API-key mode.
                          </Alert>
                        )
                      )}
                      {ownerClaudeStatus !== undefined && ownerClaudeStatus.is_current_user && ownerClaudeStatus.connected && !ownerClaudeValid && (
                        <Alert severity="warning" sx={{ mt: 0.5, py: 0 }}>
                          Your Claude subscription isn't working{ownerClaudeStatus.last_error ? ` (${ownerClaudeStatus.last_error})` : ''}.
                          Reconnect it in Settings, or use API-key mode.
                        </Alert>
                      )}
                    </Box>
                  )}
                  {code_agent_runtime === 'claude_code' && claudeCodeMode === 'subscription' && (
                    <Stack direction={{ xs: 'column', sm: 'row' }} spacing={2} sx={{ mt: 1.5 }} alignItems="flex-start">
                      <Box sx={{ flex: 1, width: '100%' }}>
                        <Typography variant="subtitle2" color="text.secondary" sx={{ mb: 1 }}>
                          Model
                        </Typography>
                        <FormControl fullWidth>
                          <Select
                            size="small"
                            value={claudeSubscriptionModel}
                            disabled={readOnly}
                            onChange={(e) => {
                              const nextModel = e.target.value
                              setClaudeSubscriptionModel(nextModel)
                              onUpdate({ claude_subscription_model: nextModel })
                            }}
                          >
                            {catalogue.claudeModels.map((m) => (
                              <MenuItem key={m.id} value={m.id}>
                                <Typography variant="body2">{m.label}</Typography>
                              </MenuItem>
                            ))}
                          </Select>
                        </FormControl>
                      </Box>
                      <CodeAgentEffortSelect
                        options={codeAgentEffortOptions}
                        value={codeAgentEffort}
                        disabled={readOnly}
                        onChange={(value) => {
                          const nextEffort = value === 'default' ? 'none' : value
                          setReasoningEffort(nextEffort)
                          onUpdate({ reasoning_effort: nextEffort })
                        }}
                      />
                    </Stack>
                  )}
                  {code_agent_runtime === 'codex_cli' && claudeCodeMode === 'subscription' && (
                    <Stack direction={{ xs: 'column', sm: 'row' }} spacing={2} sx={{ mt: 1.5 }} alignItems="flex-start">
                      <Box sx={{ flex: 1, width: '100%' }}>
                        <Typography variant="subtitle2" color="text.secondary" sx={{ mb: 1 }}>
                          Model
                        </Typography>
                        <FormControl fullWidth>
                          <Select
                            size="small"
                            value={model || catalogue.defaultCodexModel}
                            disabled={readOnly}
                            onChange={(e) => {
                              const nextModel = e.target.value
                              setModel(nextModel)
                              onUpdate({ model: nextModel })
                            }}
                          >
                            {catalogue.codexModels.map((supportedModel) => (
                              <MenuItem key={supportedModel.id} value={supportedModel.id}>
                                <Typography variant="body2">{supportedModel.label}</Typography>
                              </MenuItem>
                            ))}
                          </Select>
                        </FormControl>
                      </Box>
                      <CodeAgentEffortSelect
                        options={codeAgentEffortOptions}
                        value={codeAgentEffort}
                        disabled={readOnly}
                        onChange={(value) => {
                          const nextEffort = value === 'default' ? 'none' : value
                          setReasoningEffort(nextEffort)
                          onUpdate({ reasoning_effort: nextEffort })
                        }}
                      />
                    </Stack>
                  )}
                </Box>

                {claudeCodeMode === 'api_key' && (
                  <Stack direction={{ xs: 'column', sm: 'row' }} spacing={2} alignItems="flex-start">
                    <Box sx={{ flex: 1, width: '100%', minWidth: 0 }}>
                      <Typography variant="subtitle2" color="text.secondary" sx={{ mb: 1 }}>
                        Model
                      </Typography>
                      <AdvancedModelPicker
                        recommendedModels={RECOMMENDED_MODELS.zedExternal}
                        hint={`Select the ${code_agent_runtime === 'claude_code' ? 'Claude' : 'OpenAI'} model for code generation`}
                        selectedProvider={code_agent_runtime === 'claude_code' ? generation_model_provider : provider}
                        selectedModelId={code_agent_runtime === 'claude_code' ? generation_model : model}
                        onSelectModel={(provider, modelId) => {
                          if (code_agent_runtime === 'claude_code') {
                            setGenerationModel(modelId)
                            setGenerationModelProvider(provider)
                            onUpdate({ generation_model: modelId, generation_model_provider: provider })
                          } else {
                            setModel(modelId)
                            setProvider(provider)
                            onUpdate({ model: modelId, provider })
                          }
                        }}
                        currentType="text"
                        displayMode="short"
                      />
                    </Box>
                    <CodeAgentEffortSelect
                      options={codeAgentEffortOptions}
                      value={codeAgentEffort}
                      disabled={readOnly}
                      onChange={(value) => {
                        const nextEffort = value === 'default' ? 'none' : value
                        setReasoningEffort(nextEffort)
                        onUpdate({ reasoning_effort: nextEffort })
                      }}
                    />
                  </Stack>
                )}
              </>
            ) : code_agent_runtime === 'antigravity_cli' ? (
              <Box>
                <Typography variant="subtitle2" color="text.secondary" sx={{ mb: 1 }}>
                  Credentials
                </Typography>
                <Box sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
                  <Typography variant="body2">Google Subscription</Typography>
                  {hasAntigravitySubscription ? (
                    <CheckCircleIcon sx={{ fontSize: 14, color: 'success.main' }} />
                  ) : (
                    <Typography variant="caption" color="text.secondary">(not connected)</Typography>
                  )}
                </Box>
                {!hasAntigravitySubscription && (
                  <Typography variant="caption" color="warning.main" sx={{ display: 'block', mt: 0.5 }}>
                    Connect a Google subscription in Settings &gt; Providers.
                  </Typography>
                )}
                {catalogue.antigravityModels.length > 0 && (
                  <Stack direction={{ xs: 'column', sm: 'row' }} spacing={2} sx={{ mt: 1.5 }} alignItems="flex-start">
                    <Box sx={{ flex: 1, width: '100%' }}>
                      <Typography variant="subtitle2" color="text.secondary" sx={{ mb: 1 }}>
                        Model
                      </Typography>
                      <FormControl fullWidth>
                        <Select
                          size="small"
                          value={(!model || model === 'antigravity-default') ? catalogue.defaultAntigravityModel : model}
                          disabled={readOnly}
                          onChange={(e) => {
                            const nextModel = e.target.value
                            setModel(nextModel)
                            onUpdate({ code_agent_credential_type: 'subscription', provider: '', model: nextModel })
                          }}
                        >
                          {catalogue.antigravityModels.map((supportedModel) => (
                            <MenuItem key={supportedModel.id} value={supportedModel.id}>
                              <Typography variant="body2">{supportedModel.label}</Typography>
                            </MenuItem>
                          ))}
                        </Select>
                      </FormControl>
                    </Box>
                    <CodeAgentEffortSelect
                      options={codeAgentEffortOptions}
                      value={codeAgentEffort}
                      disabled={readOnly}
                      onChange={(value) => {
                        const nextEffort = value === 'default' ? 'none' : value
                        setReasoningEffort(nextEffort)
                        onUpdate({ reasoning_effort: nextEffort })
                      }}
                    />
                  </Stack>
                )}
              </Box>
            ) : (
              <Box>
                <Typography variant="subtitle2" color="text.secondary" sx={{ mb: 1 }}>
                  Model
                </Typography>
                <AdvancedModelPicker
                  recommendedModels={RECOMMENDED_MODELS.zedExternal}
                  hint="Select the LLM for code generation"
                  selectedProvider={provider}
                  selectedModelId={model}
                  onSelectModel={(provider, modelId) => {
                    setModel(modelId);
                    setProvider(provider);
                    onUpdate({ model: modelId, provider });
                  }}
                  currentType="text"
                  displayMode="short"
                />
              </Box>
            )}

            {code_agent_runtime === 'goose_code' && (
              <Box>
                <GooseRecipesEditor
                  recipeRepoURL={app.goose_recipe_repo_url || ''}
                  recipes={app.goose_recipes || []}
                  disabled={readOnly}
                  onChange={(next) => {
                    onUpdate({
                      goose_recipe_repo_url: next.recipeRepoURL,
                      goose_recipes: next.recipes,
                    })
                  }}
                />
              </Box>
            )}
          </Stack>

          <Divider sx={{ my: 2, display: externalRuntimeView === 'all' ? undefined : 'none' }} />

          <Box sx={{ display: externalRuntimeView === 'configuration' ? 'none' : undefined }}>
          {!embedded && (
          <Typography variant="h6" sx={{ mb: 2 }}>
            {focusedExternal ? 'Desktop' : 'Sandbox settings'}
          </Typography>
          )}
          <Typography variant="subtitle2" color="text.secondary" sx={{ mb: 0.5 }}>
            Display
          </Typography>
          <Typography variant="caption" color="text.secondary" component="p" sx={{ mb: 1.5 }}>
            Applies to sessions started directly from this agent. Spec tasks set their own resolution from the task's compute menu.
          </Typography>
          <Stack direction="row" spacing={2} sx={{ mb: 2 }}>
            <FormControl size="small" sx={{ minWidth: 160 }}>
              <Select
                value={resolution}
                onChange={(e) => {
                  const newResolution = e.target.value as '1080p' | '4k' | '5k';
                  const oldResolution = resolution; // Track previous resolution
                  setResolution(newResolution);
                  // Zoom level logic:
                  // - 1080p: always 100% (no HiDPI needed)
                  // - 4k/5k from 1080p: auto-set to 200% if zoom was default 100%
                  // - 4k/5k from 4k/5k: preserve current zoom (user may intentionally use 100% on large monitor)
                  let newZoom: number;
                  if (newResolution === '1080p') {
                    newZoom = 100;
                  } else if (oldResolution === '1080p' && zoomLevel === 100) {
                    // Coming from 1080p with default zoom - auto-set 200% for better readability
                    newZoom = 200;
                  } else {
                    // Already on 4k/5k or user set custom zoom - preserve their choice
                    newZoom = zoomLevel;
                  }
                  setZoomLevel(newZoom);
                  const updatedConfig = { ...external_agent_config, resolution: newResolution, zoom_level: newZoom };
                  setExternalAgentConfig(updatedConfig);
                  onUpdate({ external_agent_config: updatedConfig });
                }}
                disabled={readOnly}
                renderValue={(value) => value === '1080p' ? '1080p' : value === '4k' ? '4K' : '5K'}
              >
                <MenuItem value="1080p">
                  <Box>
                    <Typography variant="body2">1080p (1920×1080)</Typography>
                    <Typography variant="caption" color="text.secondary">
                      Standard HD - works with all GPUs
                    </Typography>
                  </Box>
                </MenuItem>
                <MenuItem value="4k">
                  <Box>
                    <Typography variant="body2">4K (3840×2160)</Typography>
                    <Typography variant="caption" color="text.secondary">
                      Ultra HD - requires powerful GPU
                    </Typography>
                  </Box>
                </MenuItem>
                <MenuItem value="5k">
                  <Box>
                    <Typography variant="body2">5K (5120×2880)</Typography>
                    <Typography variant="caption" color="text.secondary">
                      Maximum - for the bold
                    </Typography>
                  </Box>
                </MenuItem>
              </Select>
            </FormControl>
            {availableDesktopTypes.size > 1 && (
              <FormControl size="small" sx={{ minWidth: 180 }}>
                <Select
                  value={desktopType}
                  onChange={(e) => {
                    const newDesktopType = e.target.value as 'ubuntu' | 'sway';
                    setDesktopType(newDesktopType);
                    const updatedConfig = { ...external_agent_config, desktop_type: newDesktopType };
                    setExternalAgentConfig(updatedConfig);
                    onUpdate({ external_agent_config: updatedConfig });
                  }}
                  disabled={readOnly}
                  renderValue={(value) => value === 'ubuntu' ? 'Ubuntu Desktop' : 'Sway'}
                >
                  <MenuItem value="ubuntu">
                    <Box>
                      <Typography variant="body2">Ubuntu Desktop (25.10)</Typography>
                      <Typography variant="caption" color="text.secondary">
                        Ubuntu GNOME desktop, user friendly and recommended
                      </Typography>
                    </Box>
                  </MenuItem>
                  {availableDesktopTypes.has('sway') && (
                    <MenuItem value="sway">
                      <Box>
                        <Typography variant="body2">Sway (Ubuntu 25.10)</Typography>
                        <Typography variant="caption" color="text.secondary">
                          i3-compatible tiling WM, for advanced users
                        </Typography>
                      </Box>
                    </MenuItem>
                  )}
                </Select>
              </FormControl>
            )}
            <FormControl size="small" sx={{ minWidth: 100 }}>
              <Select
                value={refreshRate}
                onChange={(e) => {
                  const newRefreshRate = e.target.value as number;
                  setRefreshRate(newRefreshRate);
                  const updatedConfig = { ...external_agent_config, display_refresh_rate: newRefreshRate };
                  setExternalAgentConfig(updatedConfig);
                  onUpdate({ external_agent_config: updatedConfig });
                }}
                disabled={readOnly}
                renderValue={(value) => `${value} fps`}
              >
                <MenuItem value={30}>
                  <Box>
                    <Typography variant="body2">30 fps</Typography>
                    <Typography variant="caption" color="text.secondary">
                      Low bandwidth
                    </Typography>
                  </Box>
                </MenuItem>
                <MenuItem value={60}>
                  <Box>
                    <Typography variant="body2">60 fps</Typography>
                    <Typography variant="caption" color="text.secondary">
                      Standard - recommended
                    </Typography>
                  </Box>
                </MenuItem>
                <MenuItem value={120}>
                  <Box>
                    <Typography variant="body2">120 fps</Typography>
                    <Typography variant="caption" color="text.secondary">
                      Smooth - for ProMotion displays
                    </Typography>
                  </Box>
                </MenuItem>
              </Select>
            </FormControl>
          </Stack>

          {/* UI Zoom Setting */}
          <Box sx={{ mb: 2, maxWidth: 300 }}>
            <Typography variant="subtitle2" color="text.secondary" sx={{ mb: 1 }}>
              UI Zoom: {zoomLevel}%
            </Typography>
            <Typography variant="caption" color="text.secondary" sx={{ display: 'block', mb: 1.5 }}>
              {resolution === '1080p'
                ? 'Increase zoom if text is too small on your display.'
                : 'Higher resolutions require a powerful GPU. Increase zoom if text is too small.'}
            </Typography>
            <Slider
                value={zoomLevel}
                min={100}
                max={300}
                step={100}
                size="small"
                marks={[
                  { value: 100, label: '100%' },
                  { value: 200, label: '200%' },
                  { value: 300, label: '300%' },
                ]}
                onChange={(_, value) => {
                  const newZoom = value as number;
                  setZoomLevel(newZoom);
                  const updatedConfig = { ...external_agent_config, zoom_level: newZoom };
                  setExternalAgentConfig(updatedConfig);
                  onUpdate({ external_agent_config: updatedConfig });
                }}
                disabled={readOnly}
                sx={{
                  ml: 1, // Prevent thumb from being clipped at 100%
                  mr: 1, // Prevent thumb from being clipped at 300%
                  width: 'calc(100% - 16px)',
                  '& .MuiSlider-markLabel[data-index="0"]': {
                    transform: 'translateX(0%)',
                  },
                  '& .MuiSlider-markLabel[data-index="2"]': {
                    transform: 'translateX(-100%)',
                  },
                }}
              />
            </Box>
          </Box>
        </Box>
      )}

        {/* Multi-Turn Agent Configuration */}
        {default_agent_type === AGENT_TYPE_HELIX_AGENT && (
          <Box sx={{ mt: 2 }}>
            <Typography variant="subtitle1">Advanced model settings</Typography>
            <Box id="advanced-model-settings" sx={{ mt: 2 }}>
                <Typography variant="subtitle1" sx={{ mb: 2 }}>Multi-Turn Agent Configuration</Typography>

            <Box sx={{ mb: 3 }}>
              <Typography gutterBottom>Main Reasoning Model (tool calling)</Typography>
              <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }}>
                The model used for reasoning and tool calling tasks. Adjust reasoning effort based on complexity of the task.
                You will need the strongest model for this, must support tool use.
              </Typography>
              <Stack direction="row" spacing={2} alignItems="flex-start">
                <AdvancedModelPicker
                  recommendedModels={RECOMMENDED_MODELS.reasoning}
                  hint='Recommended to use o3-mini level models, should be a strong model capable of using tools and reasoning.'
                  selectedProvider={reasoning_model_provider}
                  selectedModelId={reasoning_model}
                  onSelectModel={(provider, model) => {
                    setReasoningModel(model);
                    setReasoningModelProvider(provider);
                    onUpdate({
                      reasoning_model: model,
                      reasoning_model_provider: provider,
                    });
                  }}
                  currentType="text"
                  displayMode="short"
                />
                <Box>
                  <Tooltip
                    title={getEffortTooltip(reasoning_model_effort)}
                    placement="top"
                    arrow
                  >
                    <span>
                      <Button
                        variant="text"
                        onClick={handleMainEffortClick}
                        endIcon={<ArrowDropDownIcon />}
                        disabled={readOnly}
                        sx={{
                          borderRadius: '8px',
                          color: 'text.primary',
                          textTransform: 'none',
                          fontSize: '0.875rem',
                          padding: '4px 8px',
                          height: '32px',
                          minWidth: 'auto',
                          maxWidth: '120px',
                          display: 'flex',
                          alignItems: 'center',
                          border: '1px solid #fff',
                          '&:hover': {
                            backgroundColor: (theme) => theme.palette.mode === 'light' ? "#efefef" : "#13132b",
                          },
                          ...(readOnly && {
                            opacity: 0.5,
                            pointerEvents: 'none',
                          }),
                        }}
                      >
                        <Typography
                          variant="caption"
                          component="span"
                          sx={{
                            overflow: 'hidden',
                            textOverflow: 'ellipsis',
                            whiteSpace: 'nowrap',
                            display: 'inline-block',
                            lineHeight: 1.2,
                            verticalAlign: 'middle',
                            fontSize: '0.875rem',
                          }}
                        >
                          <Stack direction="row" spacing={1} alignItems="center">
                            <BarsIcon effort={reasoning_model_effort} />
                            <Typography>
                              {reasoning_model_effort.charAt(0).toUpperCase() + reasoning_model_effort.slice(1)}
                            </Typography>
                          </Stack>
                        </Typography>
                      </Button>
                    </span>
                  </Tooltip>
                  <Menu
                    anchorEl={mainEffortMenuAnchor}
                    open={Boolean(mainEffortMenuAnchor)}
                    onClose={handleMainEffortClose}
                  >
                    {[
                      { value: 'none', tooltip: 'Reasoning disabled - no additional reasoning steps will be performed' },
                      { value: 'low', tooltip: 'Low reasoning effort - minimal reasoning steps, faster responses but may be less thorough' },
                      { value: 'medium', tooltip: 'Medium reasoning effort - balanced reasoning steps, good balance of speed and thoroughness' },
                      { value: 'high', tooltip: 'High reasoning effort - extensive reasoning steps, most thorough but may be slower' }
                    ].map(({ value, tooltip }) => (
                      <Tooltip
                        key={value}
                        title={tooltip}
                        placement="right"
                        arrow
                      >
                        <MenuItem
                          onClick={() => handleEffortSelect(value, true)}
                          selected={value === reasoning_model_effort}
                        >
                          <Stack direction="row" spacing={1} alignItems="center">
                            <BarsIcon effort={value} />
                            <Typography>
                              {value.charAt(0).toUpperCase() + value.slice(1)}
                            </Typography>
                          </Stack>
                        </MenuItem>
                      </Tooltip>
                    ))}
                  </Menu>
                </Box>
              </Stack>
            </Box>

            <Box sx={{ mb: 3 }}>
              <Typography gutterBottom>Generation Model (planning next actions)</Typography>
              <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }}>
                The model used for generating responses. Recommended to use gpt-4o level models. Must support tool use.
              </Typography>
              <AdvancedModelPicker
                recommendedModels={RECOMMENDED_MODELS.generation}
                hint='Recommended to use gpt-4o level models, should be a strong model capable of planning next actions and interpreting tool responses.'
                selectedProvider={generation_model_provider}
                selectedModelId={generation_model}
                onSelectModel={(provider, model) => {
                  setGenerationModel(model);
                  setGenerationModelProvider(provider);
                  onUpdate({
                    generation_model: model,
                    generation_model_provider: provider,
                  });
                }}
                currentType="text"
                displayMode="short"
              />
            </Box>

            <Box sx={{ mb: 3 }}>
              <Typography gutterBottom>Small Reasoning Model (tool results interpretation)</Typography>
              <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }}>
                A smaller model used for quick reasoning tasks and interpreting tool responses.
                If model doesn't support reasoning, set reasoning effort to none. Tool use is recommended but not required.
              </Typography>
              <Stack direction="row" spacing={2} alignItems="flex-start">
                <AdvancedModelPicker
                  recommendedModels={RECOMMENDED_MODELS.smallReasoning}
                  hint='Recommended to use o3-mini level models, should be a strong model capable of using tools and reasoning.'
                  selectedProvider={small_reasoning_model_provider}
                  selectedModelId={small_reasoning_model}
                  onSelectModel={(provider, model) => {
                    setSmallReasoningModel(model);
                    setSmallReasoningModelProvider(provider);
                    onUpdate({
                      small_reasoning_model: model,
                      small_reasoning_model_provider: provider,
                    });
                  }}
                  currentType="text"
                  displayMode="short"
                />
                <Box>
                  <Tooltip
                    title={getEffortTooltip(small_reasoning_model_effort)}
                    placement="top"
                    arrow
                  >
                    <span>
                      <Button
                        variant="text"
                        onClick={handleSmallEffortClick}
                        endIcon={<ArrowDropDownIcon />}
                        disabled={readOnly}
                        sx={{
                          borderRadius: '8px',
                          color: 'text.primary',
                          textTransform: 'none',
                          fontSize: '0.875rem',
                          padding: '4px 8px',
                          height: '32px',
                          minWidth: 'auto',
                          maxWidth: '120px',
                          display: 'flex',
                          alignItems: 'center',
                          border: '1px solid #fff',
                          '&:hover': {
                            backgroundColor: (theme) => theme.palette.mode === 'light' ? "#efefef" : "#13132b",
                          },
                          ...(readOnly && {
                            opacity: 0.5,
                            pointerEvents: 'none',
                          }),
                        }}
                      >
                        <Typography
                          variant="caption"
                          component="span"
                          sx={{
                            overflow: 'hidden',
                            textOverflow: 'ellipsis',
                            whiteSpace: 'nowrap',
                            display: 'inline-block',
                            lineHeight: 1.2,
                            verticalAlign: 'middle',
                            fontSize: '0.875rem',
                          }}
                        >
                          <Stack direction="row" spacing={1} alignItems="center">
                            <BarsIcon effort={small_reasoning_model_effort} />
                            <Typography>
                              {small_reasoning_model_effort.charAt(0).toUpperCase() + small_reasoning_model_effort.slice(1)}
                            </Typography>
                          </Stack>
                        </Typography>
                      </Button>
                    </span>
                  </Tooltip>
                  <Menu
                    anchorEl={smallEffortMenuAnchor}
                    open={Boolean(smallEffortMenuAnchor)}
                    onClose={handleSmallEffortClose}
                  >
                    {[
                      { value: 'none', tooltip: 'Reasoning disabled - no additional reasoning steps will be performed' },
                      { value: 'low', tooltip: 'Low effort - minimal reasoning steps, faster responses but may be less thorough' },
                      { value: 'medium', tooltip: 'Medium effort - balanced reasoning steps, good balance of speed and thoroughness' },
                      { value: 'high', tooltip: 'High effort - extensive reasoning steps, most thorough but may be slower' }
                    ].map(({ value, tooltip }) => (
                      <Tooltip
                        key={value}
                        title={tooltip}
                        placement="right"
                        arrow
                      >
                        <MenuItem
                          onClick={() => handleEffortSelect(value, false)}
                          selected={value === small_reasoning_model_effort}
                        >
                          <Stack direction="row" spacing={1} alignItems="center">
                            <BarsIcon effort={value} />
                            <Typography>
                              {value.charAt(0).toUpperCase() + value.slice(1)}
                            </Typography>
                          </Stack>
                        </MenuItem>
                      </Tooltip>
                    ))}
                  </Menu>
                </Box>
              </Stack>
            </Box>

            <Box sx={{ mb: 3 }}>
              <Typography gutterBottom>Small Generation Model</Typography>
              <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }}>
                A smaller model used for quick response generation. Recommended to use gpt-4o-mini level models.
              </Typography>
              <AdvancedModelPicker
                recommendedModels={RECOMMENDED_MODELS.smallGeneration}
                hint='Recommended to use gpt-4o level models, should be a strong model capable of planning next actions and interpreting tool responses.'
                selectedProvider={provider}
                selectedModelId={small_generation_model}
                onSelectModel={(provider, model) => {
                  setSmallGenerationModel(model);
                  setSmallGenerationModelProvider(provider);
                  onUpdate({
                    small_generation_model: model,
                    small_generation_model_provider: provider,
                  });
                }}
                currentType="text"
                displayMode="short"
              />
            </Box>

            <Box sx={{ mb: 3 }}>
              <Typography gutterBottom>Max Reasoning Iterations (per task)</Typography>
              <Box sx={{ mb: 1 }}>
                <Typography variant="body2" color="text.secondary" component="div">
                  The maximum number of reasoning iterations allowed for each reasoning task. This limit applies separately to:
                </Typography>
                <Box component="ul" sx={{ pl: 2, mt: 0.5, mb: 0.5 }}>
                  <li>Global reasoning (overall conversation planning)</li>
                  <li>Each individual skill's reasoning. Includes preparation and execution of the skill.</li>
                </Box>
                <Typography variant="body2" color="text.secondary" component="div">
                  For example, with 3 skills and max iterations set to 10, you could have up to 40 total iterations (10 for global + 10 for each skill).
                  This acts as a safety mechanism to prevent infinite loops.
                  <ResetLink field="max_iterations" value={max_iterations} onClick={() => handleReset('max_iterations')} />
                </Typography>
              </Box>

              <TextField
                sx={{ mt: 1 }}
                type="number"
                value={max_iterations}
                onChange={(e) => {
                  const value = parseInt(e.target.value) || DEFAULT_VALUES.max_iterations;
                  setMaxIterations(value);
                  debouncedUpdate('maxIterations', value);
                }}
                fullWidth
                disabled={readOnly}
                inputProps={{ min: 1 }}
              />
            </Box>
              </Box>
          </Box>
        )}
      </Box>
      )}

    </Box>
  )
}

export default AppSettings
