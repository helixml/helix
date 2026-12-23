import React, { FC, useEffect, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import CircularProgress from '@mui/material/CircularProgress';
import IconButton from '@mui/material/IconButton';
import InputBase from '@mui/material/InputBase';
import Popover from '@mui/material/Popover';
import Stack from '@mui/material/Stack';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';
import { AlertTriangle, ChevronDown, Search } from 'lucide-react'

import {
  TypesCodeAgentCredentialType,
  TypesCodeAgentExecutionConfig,
  TypesCodeAgentRuntime,
  TypesInteractiveEmbedModel,
  TypesOrgCodeAgentHarnessStatus,
  TypesProviderEndpoint,
} from '../../api/api'
import { useGetOrgByName } from '../../services/orgService'
import { useListProviders } from '../../services/providersService'
import { useClaudeSubscriptions } from '../account/ClaudeSubscriptionConnect'
import { useCodexSubscriptions } from '../../services/codexSubscriptionsService'
import { useAntigravitySubscriptions } from '../../services/antigravitySubscriptionsService'
import { useHelixOrgSettings } from '../../services/helixOrgService'
import useRouter from '../../hooks/useRouter'
import { matchesAllTokens } from '../../utils/searchUtils'
import {
  matchesStoredRef,
  ProviderIcon,
  providerRef,
} from '../create/AdvancedModelPicker'
import {
  CodeAgentModelCatalogue,
  useCodeAgentModelCatalogue,
} from '../../hooks/useCodeAgentModelCatalogue'
import {
  findHarnessStatus,
  useOrgCodeAgentHarnesses,
} from '../../services/codeAgentHarnessesService'
import NoCodeAgentsDialog from './NoCodeAgentsDialog'
import AgentHarness, { getAgentHarnessLabel } from './AgentHarness'
import { getProviderEndpointLabel } from '../providers/ProviderEndpointIcon'
import {
  providerEndpointIsConnected,
  resolveProviderEndpointRef,
  providersForCodeAgentHarness,
  providerSupportsCodeAgentRuntime,
  providersForCodeAgentRuntime,
  subscriptionLabelForRuntime,
} from '../../utils/codeAgentProviders'
import { CodeAgentConfigChangeSource } from '../../utils/codeAgentExecutionConfig'
import { parseOrgDefaultRuntime } from '../../pages/newChatLogic'
import { isLegacyNativeModel } from '../../utils/nativeModels'
import { isEmbedRouteName } from '../../utils/organizations'
import { useModelSwitcher } from '../../contexts/modelSwitcher'
import useApi from '../../hooks/useApi'
import { extractErrorMessage } from '../../hooks/useErrorCallback'
import useSnackbar from '../../hooks/useSnackbar'

type Runtime = TypesCodeAgentRuntime

interface CodeAgentConfigPickerProps {
  value?: TypesCodeAgentExecutionConfig
  botDefaultConfig?: TypesCodeAgentExecutionConfig
  disabled?: boolean
  autoSelectDefault?: boolean
  interactiveEmbedTaskId?: string
  onChange: (value: TypesCodeAgentExecutionConfig, source: CodeAgentConfigChangeSource) => void
}

interface ModelOption {
  key: string
  id: string
  label: string
  provider?: TypesProviderEndpoint
  providerLabel: string
  credentialType: TypesCodeAgentCredentialType
}

export const SELECTABLE_CODE_AGENT_RUNTIMES: ReadonlyArray<Runtime> = [
  TypesCodeAgentRuntime.CodeAgentRuntimeZedAgent,
  TypesCodeAgentRuntime.CodeAgentRuntimeGooseCode,
  TypesCodeAgentRuntime.CodeAgentRuntimeQwenCode,
  TypesCodeAgentRuntime.CodeAgentRuntimeClaudeCode,
  TypesCodeAgentRuntime.CodeAgentRuntimeCodexCLI,
  TypesCodeAgentRuntime.CodeAgentRuntimeAntigravityCLI,
  TypesCodeAgentRuntime.CodeAgentRuntimeOpenCode,
  TypesCodeAgentRuntime.CodeAgentRuntimeDeepSeekHarness,
]

const triggerSx = {
  height: 28,
  minWidth: 0,
  maxWidth: 240,
  px: 0.75,
  gap: 0.625,
  borderRadius: 1,
  color: 'text.secondary',
  fontSize: '0.75rem',
  fontWeight: 450,
  lineHeight: 1,
  letterSpacing: '-0.005em',
  textTransform: 'none',
  '&:hover': { color: 'text.primary', backgroundColor: 'action.hover' },
} as const

function isSubscriptionRuntime(runtime: Runtime): boolean {
  return runtime === TypesCodeAgentRuntime.CodeAgentRuntimeClaudeCode
    || runtime === TypesCodeAgentRuntime.CodeAgentRuntimeCodexCLI
    || runtime === TypesCodeAgentRuntime.CodeAgentRuntimeAntigravityCLI
}

// Fallback model id sent when /api/v1/config has not delivered the
// Antigravity model catalogue yet; backend treats it as "use ACP default".
export const ANTIGRAVITY_DEFAULT_MODEL = 'antigravity-default'

function apiModelOptions(providers: TypesProviderEndpoint[], organizationName?: string): ModelOption[] {
  return providers.flatMap((provider) => (provider.available_models || [])
    .filter((model) => model.enabled
      && (!model.type || model.type === 'chat' || model.type === 'text'))
    .map((model) => ({
      key: `${providerRef(provider)}:${model.id}`,
      id: model.id || '',
      label: model.id || 'Unnamed model',
      provider,
      providerLabel: getProviderEndpointLabel(provider, organizationName),
      credentialType: TypesCodeAgentCredentialType.CodeAgentCredentialTypeAPIKey,
    }))
    .filter((model) => !!model.id))
}

function providersAllowedForHarness(
  providers: TypesProviderEndpoint[],
  harness: ReturnType<typeof findHarnessStatus>,
  enforceOrgPolicy: boolean,
  runtime: Runtime,
): TypesProviderEndpoint[] {
  if (enforceOrgPolicy) return providersForCodeAgentHarness(providers, harness, runtime)
  return providersForCodeAgentRuntime(providers, runtime).filter(providerEndpointIsConnected)
}

function subscriptionModelOptions(runtime: Runtime, catalogue: CodeAgentModelCatalogue): ModelOption[] {
  if (runtime === TypesCodeAgentRuntime.CodeAgentRuntimeAntigravityCLI) {
    if (catalogue.antigravityModels.length === 0) {
      return [{
        key: ANTIGRAVITY_DEFAULT_MODEL,
        id: ANTIGRAVITY_DEFAULT_MODEL,
        label: 'Antigravity default',
        providerLabel: subscriptionLabelForRuntime(runtime),
        credentialType: TypesCodeAgentCredentialType.CodeAgentCredentialTypeSubscription,
      }]
    }
    return catalogue.antigravityModels.map((model) => ({
      key: model.id,
      id: model.id,
      label: model.label,
      providerLabel: subscriptionLabelForRuntime(runtime),
      credentialType: TypesCodeAgentCredentialType.CodeAgentCredentialTypeSubscription,
    }))
  }
  const models = runtime === TypesCodeAgentRuntime.CodeAgentRuntimeClaudeCode
    ? catalogue.claudeModels
    : catalogue.codexModels
  return models.map((model) => ({
    key: model.id,
    id: model.id,
    label: model.label,
    providerLabel: subscriptionLabelForRuntime(runtime),
    credentialType: TypesCodeAgentCredentialType.CodeAgentCredentialTypeSubscription,
  }))
}

function preferredModelOption(
  runtime: Runtime,
  options: ModelOption[],
  catalogue: CodeAgentModelCatalogue,
): ModelOption | undefined {
  const preferredModels = catalogue.currentModels(runtime)
  for (const preferred of preferredModels) {
    const option = options.find(({ id }) => {
      const normalized = (id.split('/').pop() || id).toLowerCase()
      return normalized === preferred || normalized.startsWith(`${preferred}-`)
    })
    if (option) return option
  }
  return options.find(({ id }) => !isLegacyNativeModel(id, preferredModels)) || options[0]
}

function defaultCodeAgentConfig(
  preferredRuntime: Runtime | undefined,
  selectableRuntimes: Runtime[],
  harnesses: TypesOrgCodeAgentHarnessStatus[],
  providers: TypesProviderEndpoint[],
  enforceOrgPolicy: boolean,
  claudeSubscriptionAvailable: boolean,
  codexSubscriptionAvailable: boolean,
  antigravitySubscriptionAvailable: boolean,
  catalogue: CodeAgentModelCatalogue,
): TypesCodeAgentExecutionConfig | undefined {
  const nativeRuntimes = [
    TypesCodeAgentRuntime.CodeAgentRuntimeClaudeCode,
    TypesCodeAgentRuntime.CodeAgentRuntimeCodexCLI,
    TypesCodeAgentRuntime.CodeAgentRuntimeAntigravityCLI,
  ]
  const runtimes = [...new Set([
    ...(preferredRuntime ? [preferredRuntime] : []),
    ...nativeRuntimes,
    ...selectableRuntimes,
  ])].filter((runtime) => selectableRuntimes.includes(runtime))

  for (const runtime of runtimes) {
    const subscriptionAvailable = runtime === TypesCodeAgentRuntime.CodeAgentRuntimeClaudeCode
      ? claudeSubscriptionAvailable
      : runtime === TypesCodeAgentRuntime.CodeAgentRuntimeCodexCLI
        ? codexSubscriptionAvailable
        : runtime === TypesCodeAgentRuntime.CodeAgentRuntimeAntigravityCLI && antigravitySubscriptionAvailable
    if (subscriptionAvailable) {
      return {
        runtime,
        credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeSubscription,
        model: runtime === TypesCodeAgentRuntime.CodeAgentRuntimeClaudeCode
          ? catalogue.defaultClaudeModel
          : runtime === TypesCodeAgentRuntime.CodeAgentRuntimeCodexCLI
            ? catalogue.defaultCodexModel
            : catalogue.defaultAntigravityModel,
      }
    }
  }

  for (const runtime of runtimes) {
    const harness = findHarnessStatus(harnesses, runtime)
    const option = preferredModelOption(
      runtime,
      apiModelOptions(providersAllowedForHarness(providers, harness, enforceOrgPolicy, runtime)),
      catalogue,
    )
    if (option?.provider) {
      return {
        runtime,
        credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeAPIKey,
        provider_ref: providerRef(option.provider),
        model: option.id,
      }
    }
  }
  return undefined
}

function orgDefaultCodeAgentConfig(
  preferredRuntime: Runtime | undefined,
  configured: TypesCodeAgentExecutionConfig | undefined,
  selectableRuntimes: Runtime[],
  harnesses: TypesOrgCodeAgentHarnessStatus[],
  providers: TypesProviderEndpoint[],
  catalogue: CodeAgentModelCatalogue,
): TypesCodeAgentExecutionConfig | undefined {
  if (!configured) return undefined
  if (preferredRuntime && preferredRuntime !== configured.runtime) return undefined
  const runtime = configured.runtime
  if (!runtime || !selectableRuntimes.includes(runtime)) return undefined

  const harness = findHarnessStatus(harnesses, runtime)
  if (configured.credential_type === TypesCodeAgentCredentialType.CodeAgentCredentialTypeSubscription) {
    if (!isSubscriptionRuntime(runtime)
      || harness?.subscription_enabled !== true
      || !harness.viewer_has_subscription
      || !subscriptionModelOptions(runtime, catalogue).some(({ id }) => id === configured.model)) return undefined
    return { ...configured, runtime, provider_ref: undefined }
  }

  if (configured.credential_type !== TypesCodeAgentCredentialType.CodeAgentCredentialTypeAPIKey) {
    return undefined
  }
  const allowedProviders = providersAllowedForHarness(providers, harness, true, runtime)
  const provider = resolveProviderEndpointRef(allowedProviders, configured.provider_ref)
  if (!provider || !apiModelOptions([provider]).some(({ id }) => id === configured.model)) return undefined
  return {
    ...configured,
    runtime,
    provider_ref: providerRef(provider),
  }
}

const CodeAgentConfigPicker: FC<CodeAgentConfigPickerProps> = ({
  value,
  botDefaultConfig,
  disabled = false,
  autoSelectDefault = false,
  interactiveEmbedTaskId,
  onChange,
}) => {
  const router = useRouter()
  const api = useApi()
  const apiClient = api.getApiClient()
  const queryClient = useQueryClient()
  const snackbar = useSnackbar()
  const catalogue = useCodeAgentModelCatalogue()
  const orgName = router.params.org_id
  const isEmbedRoute = isEmbedRouteName(router.name)
  const interactiveEmbedEnabled = isEmbedRoute && !!interactiveEmbedTaskId
  const interactiveEmbedModelKey = ['spec-tasks', interactiveEmbedTaskId, 'interactive-embed-model']
  const interactiveEmbedModel = useQuery({
    queryKey: interactiveEmbedModelKey,
    queryFn: async () => {
      const response = await apiClient.v1SpecTasksInteractiveEmbedModelDetail(interactiveEmbedTaskId!)
      return response.data
    },
    enabled: interactiveEmbedEnabled,
    retry: false,
  })
  const effectiveRuntime = interactiveEmbedModel.data?.runtime || value?.runtime
  const effectiveModel = interactiveEmbedModel.data?.model || value?.model
  const updateInteractiveEmbedModel = useMutation({
    mutationFn: async ({ taskId, model }: { taskId: string, model: string }) => {
      const response = await apiClient.v1SpecTasksInteractiveEmbedModelPartialUpdate(
        taskId,
        { model },
      )
      return response.data
    },
    onSuccess: async (_, { taskId }) => {
      await queryClient.invalidateQueries({
        queryKey: ['spec-tasks', taskId, 'interactive-embed-model'],
      })
    },
  })
  const { data: org, isLoading: loadingOrg } = useGetOrgByName(orgName, orgName !== undefined)
  const { data: providers = [], isLoading: loadingProviders } = useListProviders({
    loadModels: true,
    orgId: org?.id,
    enabled: !loadingOrg,
  })
  const {
    data: orgHarnesses = [],
    isLoading: loadingOrgHarnesses,
    isFetching: refetchingOrgHarnesses,
  } = useOrgCodeAgentHarnesses(org?.id, { enabled: !loadingOrg })
  const { data: claudeSubscriptions } = useClaudeSubscriptions()
  const { data: codexSubscriptions } = useCodexSubscriptions()
  const { data: antigravitySubscriptions } = useAntigravitySubscriptions()
  const shouldLoadOrgDefault = autoSelectDefault && !!orgName && !isEmbedRoute
  const {
    data: orgSettings,
    isLoading: loadingOrgSettings,
    isFetching: fetchingOrgSettings,
    isError: orgSettingsError,
  } = useHelixOrgSettings({ enabled: shouldLoadOrgDefault })

  const [anchor, setAnchor] = useState<HTMLElement | null>(null)
  const [noAgentsOpen, setNoAgentsOpen] = useState(false)
  const [query, setQuery] = useState('')
  const [legacyModelsOpen, setLegacyModelsOpen] = useState(false)
  const [runtime, setRuntime] = useState<Runtime>(
    value?.runtime || TypesCodeAgentRuntime.CodeAgentRuntimeZedAgent,
  )
  const searchRef = useRef<HTMLInputElement>(null)
  const triggerRef = useRef<HTMLButtonElement>(null)
  const onChangeRef = useRef(onChange)
  onChangeRef.current = onChange
  const interactiveEmbedTaskIdRef = useRef(interactiveEmbedTaskId)
  interactiveEmbedTaskIdRef.current = interactiveEmbedTaskId

  useEffect(() => {
    if (interactiveEmbedEnabled && interactiveEmbedModel.data?.runtime) {
      setRuntime(interactiveEmbedModel.data.runtime)
    }
  }, [interactiveEmbedEnabled, interactiveEmbedModel.data?.runtime])

  // Organization policy controls which runtimes and provider endpoints may be
  // used. Models remain task-level choices from each allowed provider's live
  // model list.
  const selectableRuntimes = isEmbedRoute
    ? effectiveRuntime ? [effectiveRuntime] : []
    : !orgName
    ? [...SELECTABLE_CODE_AGENT_RUNTIMES]
    : SELECTABLE_CODE_AGENT_RUNTIMES.filter((option) =>
      findHarnessStatus(orgHarnesses, option)?.enabled)
  const runtimeStatus = findHarnessStatus(orgHarnesses, runtime)
  const settingsLoaded = !loadingOrg && !loadingOrgHarnesses && !loadingProviders
  const orgDefaultSettled = !shouldLoadOrgDefault
    || (!loadingOrgSettings && !fetchingOrgSettings)
  // The model catalogue arrives with /api/v1/config; until it has, a default
  // would be an empty model.
  const catalogueLoaded = catalogue.claudeModels.length > 0
    || catalogue.codexModels.length > 0
    || catalogue.antigravityModels.length > 0
  const policySettled = settingsLoaded && !refetchingOrgHarnesses && orgDefaultSettled && catalogueLoaded
  const hasAnyRuntime = selectableRuntimes.length > 0
  const selectedRuntimeEnabled = !orgName
    || !!findHarnessStatus(orgHarnesses, value?.runtime)?.enabled
  const configuredRuntimeStatus = findHarnessStatus(orgHarnesses, value?.runtime)
  const runtimeProviders = providersForCodeAgentRuntime(providers, value?.runtime)
  const selectedProvider = resolveProviderEndpointRef(runtimeProviders, value?.provider_ref)
  const selectedProviderRuntimeCompatible = value?.credential_type
    === TypesCodeAgentCredentialType.CodeAgentCredentialTypeSubscription
    || (!!selectedProvider
      && providerEndpointIsConnected(selectedProvider)
      && providerSupportsCodeAgentRuntime(selectedProvider, value?.runtime))
  const selectedSourceAllowed = selectedProviderRuntimeCompatible
    && (!orgName
      || (value?.credential_type === TypesCodeAgentCredentialType.CodeAgentCredentialTypeSubscription
      ? configuredRuntimeStatus?.subscription_enabled === true
        && !!configuredRuntimeStatus?.viewer_has_subscription
      : !!value?.provider_ref && selectedProviderRuntimeCompatible
        && configuredRuntimeStatus?.subscription_enabled !== true
        && (configuredRuntimeStatus?.provider_refs == null
        || configuredRuntimeStatus.provider_refs.some((ref) =>
          resolveProviderEndpointRef(runtimeProviders, ref)?.id === selectedProvider.id))))
  const selectedConfigurationAllowed = isEmbedRoute
    ? !!effectiveRuntime && !!effectiveModel
    : selectedRuntimeEnabled && selectedSourceAllowed
  const unconfigured = !effectiveRuntime
    || !effectiveModel
    || (policySettled && !selectedConfigurationAllowed)

  const claudeStatus = findHarnessStatus(
    orgHarnesses,
    TypesCodeAgentRuntime.CodeAgentRuntimeClaudeCode,
  )
  const codexStatus = findHarnessStatus(
    orgHarnesses,
    TypesCodeAgentRuntime.CodeAgentRuntimeCodexCLI,
  )
  const antigravityStatus = findHarnessStatus(
    orgHarnesses,
    TypesCodeAgentRuntime.CodeAgentRuntimeAntigravityCLI,
  )
  const claudeSubscriptionDefaultAvailable = orgName
    ? !!claudeStatus?.enabled
      && claudeStatus.subscription_enabled === true
      && !!claudeStatus.viewer_has_subscription
    : !!claudeSubscriptions?.some((subscription) => subscription.owner_type === 'user')
  const codexSubscriptionDefaultAvailable = orgName
    ? !!codexStatus?.enabled
      && codexStatus.subscription_enabled === true
      && !!codexStatus.viewer_has_subscription
    : !!codexSubscriptions?.some((subscription) => subscription.owner_type === 'user')
  const antigravitySubscriptionDefaultAvailable = orgName
    ? !!antigravityStatus?.enabled
      && antigravityStatus.subscription_enabled === true
      && !!antigravityStatus.viewer_has_subscription
    : !!antigravitySubscriptions?.some((subscription) => subscription.owner_type === 'user' && subscription.status === 'active')

  const orgDefaultValue = orgSettings?.specs?.find((spec) => spec.key === 'agent.default')?.value
  const configuredOrgDefault = parseOrgDefaultRuntime(orgDefaultValue)
  const orgSettingsUnavailable = orgSettingsError && !orgSettings
  const inheritedDefault = orgDefaultCodeAgentConfig(
    value?.runtime,
    configuredOrgDefault,
    selectableRuntimes,
    orgHarnesses,
    providers,
    catalogue,
  )
  const automaticDefault = inheritedDefault || defaultCodeAgentConfig(
    value?.runtime,
    selectableRuntimes,
    orgHarnesses,
    providers,
    !!orgName,
    claudeSubscriptionDefaultAvailable,
    codexSubscriptionDefaultAvailable,
    antigravitySubscriptionDefaultAvailable,
    catalogue,
  )

  useEffect(() => {
    if (!autoSelectDefault || !policySettled) return
    if ((value?.model && selectedConfigurationAllowed) || orgSettingsUnavailable) return
    if (automaticDefault) onChangeRef.current(automaticDefault, 'auto')
  }, [
    autoSelectDefault,
    value?.runtime,
    value?.model,
    policySettled,
    selectedConfigurationAllowed,
    orgSettingsUnavailable,
    automaticDefault?.runtime,
    automaticDefault?.credential_type,
    automaticDefault?.provider_ref,
    automaticDefault?.model,
    automaticDefault?.reasoning_effort,
  ])

  const openPicker = (element: HTMLElement) => {
    const selected = effectiveRuntime && (isEmbedRoute
      || !orgName || findHarnessStatus(orgHarnesses, effectiveRuntime)?.enabled)
      ? effectiveRuntime as Runtime
      : selectableRuntimes[0] || TypesCodeAgentRuntime.CodeAgentRuntimeZedAgent
    setRuntime(selected)
    setQuery('')
    setAnchor(element)
    requestAnimationFrame(() => searchRef.current?.focus())
  }

  const triggerDisabled = disabled || (isEmbedRoute && !interactiveEmbedModel.isSuccess)
    || updateInteractiveEmbedModel.isPending
  const handleTrigger = (element: HTMLElement) => {
    // Nothing to pick from: explain and offer the fix rather than opening an
    // empty popover.
    if (policySettled && !hasAnyRuntime) {
      setNoAgentsOpen(true)
      return
    }
    openPicker(element)
  }
  const handleTriggerRef = useRef(handleTrigger)
  handleTriggerRef.current = handleTrigger
  const modelSwitcher = useModelSwitcher()
  const registerModelSwitcher = modelSwitcher?.register
  useEffect(() => {
    if (!registerModelSwitcher || triggerDisabled) return
    return registerModelSwitcher(() => {
      const trigger = triggerRef.current
      if (!trigger) return
      trigger.scrollIntoView({ block: 'nearest' })
      handleTriggerRef.current(trigger)
    })
  }, [registerModelSwitcher, triggerDisabled])

  const selectRuntime = (nextRuntime: Runtime) => {
    setRuntime(nextRuntime)
    setQuery('')
    setLegacyModelsOpen(false)
  }

  const subscriptionAvailable = orgName
    ? isSubscriptionRuntime(runtime)
      && runtimeStatus?.subscription_enabled === true
      && !!runtimeStatus?.viewer_has_subscription
    : isSubscriptionRuntime(runtime) && !!(runtime === TypesCodeAgentRuntime.CodeAgentRuntimeClaudeCode
      ? claudeSubscriptions
      : runtime === TypesCodeAgentRuntime.CodeAgentRuntimeCodexCLI
        ? codexSubscriptions
        : antigravitySubscriptions)?.some((subscription) => subscription.owner_type === 'user')
  const organizationName = org?.display_name || org?.name
  const allowedProviders = providersAllowedForHarness(providers, runtimeStatus, !!orgName, runtime)
  const embedModels: ModelOption[] = (interactiveEmbedModel.data?.models || [])
    .filter((model): model is TypesInteractiveEmbedModel & { id: string } => !!model.id)
    .map((model) => ({
      key: model.id,
      id: model.id,
      label: model.name || model.id,
      providerLabel: 'Current provider',
      credentialType: TypesCodeAgentCredentialType.CodeAgentCredentialTypeAPIKey,
    }))
  const models = isEmbedRoute
    ? embedModels
    : [
      ...(subscriptionAvailable ? subscriptionModelOptions(runtime, catalogue) : []),
      ...apiModelOptions(allowedProviders, organizationName),
    ]
  const visibleModels = models.filter((model) => matchesAllTokens(
    query,
    model.label,
    model.id,
    model.providerLabel,
    getAgentHarnessLabel(runtime),
  ))
  const currentIds = catalogue.currentModels(runtime)
  const currentModels = visibleModels.filter((model) =>
    !isLegacyNativeModel(model.id, currentIds))
  const legacyModels = visibleModels.filter((model) =>
    isLegacyNativeModel(model.id, currentIds))
  const configuredProviders = providersAllowedForHarness(
    providers,
    configuredRuntimeStatus,
    !!orgName,
    value?.runtime || runtime,
  )
  const configuredModels = value?.credential_type
    === TypesCodeAgentCredentialType.CodeAgentCredentialTypeSubscription
    && value.runtime
    ? subscriptionModelOptions(value.runtime, catalogue)
    : apiModelOptions(configuredProviders, organizationName)
  const currentModel = effectiveModel
  const modelLabel = (isEmbedRoute ? embedModels : configuredModels).find((model) => model.id === currentModel
    && (!model.provider || matchesStoredRef(model.provider, value?.provider_ref || '', providers)))?.label
    || currentModel?.split('/').pop()
    || 'Select model'
  const differsFromBotDefault = !!value && !!botDefaultConfig && (
    value?.runtime !== botDefaultConfig.runtime
    || value?.credential_type !== botDefaultConfig.credential_type
    || (value?.provider_ref || '') !== (botDefaultConfig.provider_ref || '')
    || value?.model !== botDefaultConfig.model
    || (value?.reasoning_effort || '') !== (botDefaultConfig.reasoning_effort || '')
    || (value?.service_tier || '') !== (botDefaultConfig.service_tier || '')
    || (value?.goose_recipe_repo_url || '') !== (botDefaultConfig.goose_recipe_repo_url || '')
    || JSON.stringify(value?.goose_recipes || []) !== JSON.stringify(botDefaultConfig.goose_recipes || [])
  )
  const configProviderLabel = (config?: TypesCodeAgentExecutionConfig) => {
    if (!config) return ''
    if (config.credential_type === TypesCodeAgentCredentialType.CodeAgentCredentialTypeSubscription) {
      return subscriptionLabelForRuntime(config.runtime)
    }
    const provider = resolveProviderEndpointRef(
      providersForCodeAgentRuntime(providers, config.runtime),
      config.provider_ref,
    )
    return provider ? getProviderEndpointLabel(provider, organizationName) : config.provider_ref || 'Unknown provider'
  }

  const chooseModel = async (model: ModelOption) => {
    if (interactiveEmbedEnabled) {
      if (model.id !== interactiveEmbedModel.data?.model) {
        try {
          const response = await updateInteractiveEmbedModel.mutateAsync({
            taskId: interactiveEmbedTaskId,
            model: model.id,
          })
          snackbar.success(response.agent_thread_restarted
            ? 'Model changed. Started a new agent thread.'
            : 'Model changed.')
        } catch (error) {
          snackbar.error(`Failed to change model: ${extractErrorMessage(error)}`)
          return
        }
      }
      if (interactiveEmbedTaskIdRef.current === interactiveEmbedTaskId) setAnchor(null)
      return
    }
    const sameRuntime = value?.runtime === runtime
      && value?.credential_type === model.credentialType
      && (model.provider
        ? matchesStoredRef(model.provider, value?.provider_ref || '', providers)
        : !value?.provider_ref)
    onChange({
      runtime,
      credential_type: model.credentialType,
      provider_ref: model.provider ? providerRef(model.provider) : undefined,
      model: model.id,
      reasoning_effort: sameRuntime ? value?.reasoning_effort : undefined,
      service_tier: runtime === TypesCodeAgentRuntime.CodeAgentRuntimeCodexCLI && sameRuntime
        ? value?.service_tier
        : undefined,
      goose_recipe_repo_url: runtime === TypesCodeAgentRuntime.CodeAgentRuntimeGooseCode
        ? value?.goose_recipe_repo_url
        : undefined,
      goose_recipes: runtime === TypesCodeAgentRuntime.CodeAgentRuntimeGooseCode
        ? value?.goose_recipes
        : undefined,
    }, 'user')
    setAnchor(null)
  }

  const renderModelOption = (model: ModelOption) => {
    const selected = isEmbedRoute
      ? effectiveRuntime === runtime && currentModel === model.id
      : value?.runtime === runtime
        && value?.credential_type === model.credentialType
        && currentModel === model.id
        && (!model.provider || matchesStoredRef(model.provider, value?.provider_ref || '', providers))
    return (
      <Button
        key={model.key}
        aria-label={`Select ${model.label} from ${model.providerLabel}`}
        fullWidth
        disabled={updateInteractiveEmbedModel.isPending}
        onClick={() => void chooseModel(model)}
        sx={{
          minHeight: 52,
          px: 1.25,
          py: 0.75,
          mb: 0.25,
          borderRadius: 1,
          justifyContent: 'flex-start',
          textAlign: 'left',
          textTransform: 'none',
          bgcolor: selected ? 'action.selected' : 'transparent',
          '&:hover': { bgcolor: 'action.hover' },
        }}
      >
        <Box sx={{ minWidth: 0, flex: 1 }}>
          <Typography variant="body2" color="text.primary" noWrap>{model.label}</Typography>
          <Stack direction="row" alignItems="center" spacing={0.75} sx={{ mt: 0.5 }}>
            {model.provider
              ? <ProviderIcon provider={model.provider} size={13} />
              : <AgentHarness runtime={runtime} variant="short" size={13} showTooltip={false} />}
            <Typography variant="caption" color="text.secondary" noWrap>{model.providerLabel}</Typography>
          </Stack>
        </Box>
      </Button>
    )
  }

  return (
    <>
      <Tooltip title={interactiveEmbedModel.isError
        ? `Model selection unavailable: ${extractErrorMessage(interactiveEmbedModel.error)}`
        : unconfigured ? '' : isEmbedRoute ? 'Change model' : 'Change coding agent and model'}>
        <Box component="span" sx={{ display: 'inline-flex', minWidth: 0 }}>
          <Button
            ref={triggerRef}
            aria-label="Change coding agent"
            disabled={triggerDisabled}
            onClick={(event) => handleTrigger(event.currentTarget)}
            sx={triggerSx}
          >
            {unconfigured ? (
              <>
                <AlertTriangle size={14} aria-hidden="true" />
                <Box component="span">Configure runtime</Box>
              </>
            ) : (
              <>
                {/*
                  One control for both: the runtime mark and name, then the
                  model it runs. They were two buttons opening the same popover,
                  which read as two independent settings.
                */}
                {/* The mark identifies the runtime, so naming it too is redundant. */}
                <Box component="span" sx={{ display: 'inline-flex', flexShrink: 0 }}>
                  <AgentHarness runtime={effectiveRuntime || runtime} variant="short" size={16} />
                </Box>
                <Box component="span" sx={{ minWidth: 0, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                  {modelLabel.replace(/ \(.+\)$/, '')}
                </Box>
                <ChevronDown size={13} aria-hidden="true" />
              </>
            )}
          </Button>
        </Box>
      </Tooltip>

      <Popover
        open={!!anchor}
        anchorEl={anchor}
        onClose={() => setAnchor(null)}
        anchorOrigin={{ vertical: 'top', horizontal: 'left' }}
        transformOrigin={{ vertical: 'bottom', horizontal: 'left' }}
        slotProps={{
          paper: {
            sx: {
              width: 430,
              height: 440,
              maxWidth: 'calc(100vw - 16px)',
              borderRadius: 1.5,
              border: '1px solid',
              borderColor: 'divider',
              boxShadow: 12,
              overflow: 'hidden',
            },
          },
        }}
      >
        <Stack direction="row" sx={{ height: '100%' }}>
          <Stack
            spacing={0.5}
            sx={{
              width: 50,
              minHeight: 0,
              flexShrink: 0,
              p: 0.75,
              borderRight: '1px solid',
              borderColor: 'divider',
              overflowY: 'auto',
              // The 38px buttons plus 6px padding exactly meet the 50px rail, so
              // a sub-pixel overflow was drawing a themed horizontal scrollbar
              // across the bottom of the rail.
              overflowX: 'hidden',
            }}
          >
            {selectableRuntimes.map((option) => (
              <IconButton
                key={option}
                aria-label={getAgentHarnessLabel(option)}
                onClick={() => selectRuntime(option)}
                sx={{
                  width: 38,
                  height: 38,
                  borderRadius: 1,
                  color: option === runtime ? 'text.primary' : 'text.secondary',
                  bgcolor: option === runtime ? 'action.selected' : 'transparent',
                  '&:hover': { bgcolor: 'action.selected' },
                }}
              >
                <AgentHarness runtime={option} variant="short" size={20} tooltipPlacement="left" />
              </IconButton>
            ))}
          </Stack>

          <Stack sx={{ minWidth: 0, flex: 1, bgcolor: 'background.paper' }}>
            <Box sx={{ px: 1.5, pt: 1.25 }}>
              {differsFromBotDefault && botDefaultConfig && (
                <Stack spacing={0.75} sx={{ mb: 1 }}>
                  <Stack
                    direction="row"
                    alignItems="center"
                    spacing={1}
                    sx={{ p: 1, borderRadius: 1, border: '1px solid', borderColor: 'divider' }}
                  >
                    <AgentHarness runtime={value?.runtime || runtime} variant="short" size={16} />
                    <Box sx={{ minWidth: 0, flex: 1 }}>
                      <Typography variant="caption" color="text.secondary">Current chat</Typography>
                      <Typography variant="body2" noWrap>
                        {[value?.model, configProviderLabel(value)].filter(Boolean).join(' - ')}
                      </Typography>
                    </Box>
                  </Stack>
                  <Stack
                    direction="row"
                    alignItems="center"
                    spacing={1}
                    sx={{ p: 1, borderRadius: 1, bgcolor: 'action.hover' }}
                  >
                    <AgentHarness runtime={botDefaultConfig.runtime} variant="short" size={16} />
                    <Box sx={{ minWidth: 0, flex: 1 }}>
                      <Typography variant="caption" color="text.secondary">Bot settings</Typography>
                      <Typography variant="body2" noWrap>
                        {[botDefaultConfig.model, configProviderLabel(botDefaultConfig)].filter(Boolean).join(' - ')}
                      </Typography>
                    </Box>
                    <Button
                      size="small"
                      disabled={disabled}
                      onClick={() => {
                        onChange(botDefaultConfig, 'user')
                        setAnchor(null)
                      }}
                      sx={{ flexShrink: 0, textTransform: 'none' }}
                    >
                      Use bot settings
                    </Button>
                  </Stack>
                </Stack>
              )}
              <AgentHarness runtime={runtime} variant="long" size={17} showTooltip={false} />

              <Stack
                direction="row"
                alignItems="center"
                spacing={1}
                sx={{ height: 38, borderBottom: '1px solid', borderColor: 'divider' }}
              >
                <Search size={17} />
                <InputBase
                  inputRef={searchRef}
                  value={query}
                  onChange={(event) => setQuery(event.target.value)}
                  placeholder="Search models…"
                  fullWidth
                  inputProps={{ 'aria-label': 'Search models' }}
                  sx={{ fontSize: '0.875rem' }}
                />
                {(loadingOrg || loadingProviders || loadingOrgHarnesses) && <CircularProgress size={15} />}
              </Stack>
            </Box>

            <Box sx={{ minHeight: 0, flex: 1, overflowY: 'auto', p: 1 }}>
              {currentModels.map(renderModelOption)}
              {!query && legacyModels.length > 0 && (
                <Button
                  fullWidth
                  aria-expanded={legacyModelsOpen}
                  aria-label={`${legacyModelsOpen ? 'Hide' : 'Show'} Legacy models`}
                  onClick={() => setLegacyModelsOpen((open) => !open)}
                  sx={{
                    minHeight: 38,
                    px: 1.25,
                    mb: 0.5,
                    justifyContent: 'space-between',
                    color: 'text.secondary',
                    textTransform: 'none',
                  }}
                >
                  <Box component="span">Legacy models ({legacyModels.length})</Box>
                  <ChevronDown
                    size={15}
                    style={{ transform: legacyModelsOpen ? 'rotate(180deg)' : undefined }}
                  />
                </Button>
              )}
              {(query || legacyModelsOpen) && legacyModels.map(renderModelOption)}
              {!loadingProviders && visibleModels.length === 0 && (
                <Typography variant="body2" color="text.secondary" sx={{ px: 1, py: 2 }}>
                  {selectableRuntimes.length === 0
                    ? 'No coding agents are enabled for this organization yet.'
                    : 'No models found'}
                </Typography>
              )}
            </Box>

          </Stack>
        </Stack>
      </Popover>

      <NoCodeAgentsDialog open={noAgentsOpen} onClose={() => setNoAgentsOpen(false)} />
    </>
  )
}

export default CodeAgentConfigPicker
