import { FC, ReactNode } from 'react'
import Box from '@mui/material/Box'
import CircularProgress from '@mui/material/CircularProgress'
import IconButton from '@mui/material/IconButton'
import Stack from '@mui/material/Stack'
import Switch from '@mui/material/Switch'
import Tooltip from '@mui/material/Tooltip'
import Typography from '@mui/material/Typography'
import { Info } from 'lucide-react'

import {
  TypesOrgCodeAgentHarnessStatus,
  TypesOrgCodeAgentHarnessUpdate,
  TypesProviderEndpoint,
} from '../../api/api'
import CodeAgentHarnessRow, { HARNESS_SWITCH_SLOT_SX, HarnessHealth } from './CodeAgentHarnessRow'
import { providerRef } from '../create/AdvancedModelPicker'
import { getAgentHarnessLabel } from '../agent/AgentHarness'
import { getProviderEndpointLabel } from './ProviderEndpointIcon'
import {
  providerEndpointIsConnected,
  resolveProviderEndpointRef,
  providersForCodeAgentRuntime,
  requiredProviderNameForRuntime,
  runtimeSupportsAPIProviders,
  subscriptionLabelForRuntime,
} from '../../utils/codeAgentProviders'

const PROVIDERS_HELP =
  'API-provider mode is exclusive with subscription mode. Enabled providers expose their models in the task chat.'

const CodeAgentHarnessesSection: FC<{
  harnesses: TypesOrgCodeAgentHarnessStatus[]
  endpoints: TypesProviderEndpoint[]
  loading?: boolean
  readOnly?: boolean
  organizationName?: string
  subscriptionAction?: (runtime: string) => ReactNode
  subscriptionIdentity?: (runtime: string) => ReactNode
  onChange: (update: TypesOrgCodeAgentHarnessUpdate) => void
}> = ({
  harnesses,
  endpoints,
  loading = false,
  readOnly = false,
  organizationName,
  subscriptionAction,
  subscriptionIdentity,
  onChange,
}) => {
  if (loading) {
    return (
      <Stack direction="row" alignItems="center" spacing={1.5} sx={{ py: 3 }}>
        <CircularProgress size={16} />
        <Typography variant="body2" color="text.secondary">
          Loading coding runtimes...
        </Typography>
      </Stack>
    )
  }

  return (
    <Box sx={{ borderTop: '1px solid', borderColor: 'divider' }}>
      {harnesses.map((harness) => {
        const supportsAPIProviders = runtimeSupportsAPIProviders(harness.runtime)
        const compatibleEndpoints = providersForCodeAgentRuntime(endpoints, harness.runtime)
        const connectedEndpoints = compatibleEndpoints.filter(providerEndpointIsConnected)
        const allowedProviderRefs = harness.provider_refs
        const subscriptionEnabled = harness.subscription_enabled === true
        const allowedEndpoints = subscriptionEnabled
          ? []
          : allowedProviderRefs == null
            ? connectedEndpoints
            : connectedEndpoints.filter((endpoint) =>
              allowedProviderRefs.some((ref) => resolveProviderEndpointRef(connectedEndpoints, ref)?.id === endpoint.id))
        const viewerHasSubscription = !!harness.viewer_has_subscription
        const hasSubscription = harness.supports_subscription
          && subscriptionEnabled
          && viewerHasSubscription
        const harnessLabel = getAgentHarnessLabel(harness.runtime || '')
        const health: HarnessHealth = !harness.enabled
          ? 'unavailable'
          : allowedEndpoints.length > 0 || hasSubscription
            ? 'ready'
            : 'attention'
        const status = !harness.enabled
          ? 'Disabled'
          : health === 'ready'
            ? 'Ready'
            : !supportsAPIProviders
              ? (viewerHasSubscription ? 'Subscription disabled' : 'Not connected')
              : 'No providers available'
        const subscriptionActionNode = harness.supports_subscription
          ? subscriptionAction?.(harness.runtime || '')
          : null
        const subscriptionIdentityNode = subscriptionIdentity?.(harness.runtime || '')
        const requiredProviderName = requiredProviderNameForRuntime(harness.runtime)

        return (
          <CodeAgentHarnessRow
            key={harness.runtime}
            runtime={harness.runtime || ''}
            health={health}
            status={status}
            enabled={harness.enabled ?? false}
            disabled={readOnly}
            onToggle={(enabled) => onChange({ runtime: harness.runtime!, enabled })}
          >
            <Stack spacing={2}>
              {harness.supports_subscription && (
                <Box
                  sx={{
                    display: 'grid',
                    gridTemplateColumns: { xs: 'minmax(0, 1fr) auto', sm: 'minmax(0, 1fr) auto auto' },
                    alignItems: 'center',
                    columnGap: 1.5,
                    rowGap: { xs: 0.75, sm: 0.25 },
                  }}
                >
                  <Typography
                    variant="body2"
                    sx={{ fontWeight: 500, color: 'text.primary', gridColumn: 1, gridRow: 1, minWidth: 0 }}
                  >
                    {subscriptionLabelForRuntime(harness.runtime)}
                  </Typography>

                  <Box
                    sx={{
                      gridColumn: { xs: '1 / -1', sm: 1 },
                      gridRow: 2,
                      minWidth: 0,
                    }}
                  >
                    <Typography variant="caption" color="text.secondary" sx={{ display: 'block' }}>
                      {harness.subscription_owner_name
                        ? `Subscription owner: ${harness.subscription_owner_name}`
                        : subscriptionIdentityNode
                        || (viewerHasSubscription ? 'Connected' : 'Not connected')}
                    </Typography>
                    {harness.subscription_owner_name && organizationName && (
                      <Typography variant="caption" color="text.secondary" sx={{ display: 'block', mt: 0.25 }}>
                        Delegated to: {organizationName}
                      </Typography>
                    )}
                    {harness.subscription_owner_name && harness.subscription_credential_type === 'setup_token' && (
                      <Typography variant="caption" color="text.secondary" sx={{ display: 'block', mt: 0.25 }}>
                        Authentication: Setup token
                      </Typography>
                    )}
                  </Box>

                  {subscriptionActionNode && (
                    <Box
                      sx={{
                        gridColumn: { xs: '1 / -1', sm: 2 },
                        gridRow: { xs: 3, sm: '1 / span 2' },
                        justifySelf: { xs: 'start', sm: 'end' },
                        pt: { xs: 0.5, sm: 0 },
                        '& .MuiButton-root': {
                          textTransform: 'none',
                          whiteSpace: 'nowrap',
                          height: 32,
                          minHeight: 32,
                          py: 0,
                          px: 1.5,
                          fontSize: '0.8125rem',
                        },
                      }}
                    >
                      {subscriptionActionNode}
                    </Box>
                  )}

                  <Box
                    sx={{
                      gridColumn: { xs: 2, sm: 3 },
                      gridRow: { xs: 1, sm: '1 / span 2' },
                      justifySelf: 'end',
                    }}
                  >
                    <Tooltip
                      title="Connect a subscription first"
                      disableHoverListener={viewerHasSubscription}
                      disableFocusListener={viewerHasSubscription}
                    >
                      <Box sx={HARNESS_SWITCH_SLOT_SX} component="span">
                        <Switch
                          size="small"
                          color="secondary"
                          checked={subscriptionEnabled}
                          disabled={readOnly || !viewerHasSubscription}
                          inputProps={{
                            'aria-label': `${subscriptionEnabled ? 'Disable' : 'Enable'} subscription for ${harnessLabel}`,
                          }}
                          onChange={(_, enabled) => onChange({
                            runtime: harness.runtime!,
                            enabled: harness.enabled ?? false,
                            subscription_enabled: enabled,
                            ...(enabled ? { provider_refs: [] } : {}),
                          })}
                        />
                      </Box>
                    </Tooltip>
                  </Box>
                </Box>
              )}

              {supportsAPIProviders && (
              <Box
                sx={harness.supports_subscription ? {
                  pt: 1.5,
                  borderTop: '1px solid',
                  borderColor: (theme) => theme.palette.mode === 'dark' ? 'rgba(255,255,255,0.06)' : 'rgba(0,0,0,0.06)',
                } : undefined}
              >
                <Stack direction="row" alignItems="center" spacing={0.25} sx={{ mb: 0.25 }}>
                  <Typography variant="body2" sx={{ fontWeight: 500, color: 'text.primary' }}>
                    API providers
                  </Typography>
                  <Tooltip title={PROVIDERS_HELP}>
                    <IconButton
                      size="small"
                      aria-label={PROVIDERS_HELP}
                      sx={{
                        width: 24,
                        height: 24,
                        color: 'text.secondary',
                        '&:hover': { color: 'text.primary' },
                      }}
                    >
                      <Info size={14} />
                    </IconButton>
                  </Tooltip>
                </Stack>
                <Typography variant="caption" color="text.secondary" sx={{ display: 'block', mb: 0.5 }}>
                  {harness.provider_refs == null
                    ? 'Inheriting all compatible providers'
                    : harness.provider_refs.length === 0
                      ? 'No API providers enabled'
                      : `${harness.provider_refs.length} API ${harness.provider_refs.length === 1 ? 'provider' : 'providers'} enabled`}
                </Typography>
                {compatibleEndpoints.length > 0 ? (
                  <Stack
                    sx={{
                      '& > *': {
                        py: 1,
                        minHeight: 38,
                        borderBottom: '1px solid',
                        borderColor: 'divider',
                      },
                      '& > *:last-child': { borderBottom: 'none', pb: 0 },
                    }}
                  >
                    {compatibleEndpoints.map((endpoint) => {
                      const ref = providerRef(endpoint)
                      const endpointLabel = getProviderEndpointLabel(endpoint, organizationName)
                      const connected = providerEndpointIsConnected(endpoint)
                      const checked = !subscriptionEnabled
                        && connected
                        && (allowedProviderRefs == null
                        || allowedProviderRefs.some((candidate) => resolveProviderEndpointRef(compatibleEndpoints, candidate)?.id === endpoint.id))
                      return (
                        <Stack
                          key={ref}
                          direction="row"
                          alignItems="center"
                          justifyContent="space-between"
                          spacing={1}
                        >
                          <Box sx={{ minWidth: 0 }}>
                            <Typography variant="body2">{endpointLabel}</Typography>
                            {!connected && (
                              <Typography variant="caption" color="text.secondary">
                                Not connected
                              </Typography>
                            )}
                          </Box>
                          <Tooltip
                            title="Connect this provider with a valid API key first"
                            disableHoverListener={connected}
                            disableFocusListener={connected}
                          >
                            <Box sx={HARNESS_SWITCH_SLOT_SX} component="span">
                              <Switch
                                size="small"
                                color="secondary"
                                checked={checked}
                                disabled={readOnly || !connected}
                                inputProps={{
                                  'aria-label': `${checked ? 'Disable' : 'Enable'} ${endpointLabel} for ${harnessLabel}`,
                                }}
                                onChange={(_, enabled) => {
                                  const current = harness.provider_refs == null
                                    ? [...new Set(compatibleEndpoints.map(providerRef))]
                                    : harness.provider_refs.map((candidate) =>
                                      resolveProviderEndpointRef(compatibleEndpoints, candidate))
                                      .filter((endpoint): endpoint is TypesProviderEndpoint => !!endpoint)
                                      .map(providerRef)
                                  const next = enabled
                                    ? [...new Set([...current, ref])]
                                    : current.filter((candidate) => candidate !== ref)
                                  onChange({
                                    runtime: harness.runtime!,
                                    enabled: harness.enabled ?? false,
                                    provider_refs: next,
                                    ...(enabled ? { subscription_enabled: false } : {}),
                                  })
                                }}
                              />
                            </Box>
                          </Tooltip>
                        </Stack>
                      )
                    })}
                  </Stack>
                ) : (
                  <Typography variant="body2" color="text.secondary">
                    {requiredProviderName
                      ? `Add the ${requiredProviderName} provider with an API key to use API mode.`
                      : 'No API providers with available models are connected.'}
                  </Typography>
                )}
              </Box>
              )}
            </Stack>
          </CodeAgentHarnessRow>
        )
      })}
    </Box>
  )
}

export default CodeAgentHarnessesSection
