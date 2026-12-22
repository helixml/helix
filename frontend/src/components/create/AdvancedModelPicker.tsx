import React, { useState, useMemo, useEffect, useRef } from 'react';
import DialogTitle from '@mui/material/DialogTitle';
import DialogContent from '@mui/material/DialogContent';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import TextField from '@mui/material/TextField';
import List from '@mui/material/List';
import ListItem from '@mui/material/ListItem';
import Stack from '@mui/material/Stack';
import IconButton from '@mui/material/IconButton';
import Avatar from '@mui/material/Avatar';
import InputAdornment from '@mui/material/InputAdornment';
import CircularProgress from '@mui/material/CircularProgress';
import Button from '@mui/material/Button';
import Tooltip from '@mui/material/Tooltip';
import Switch from '@mui/material/Switch';
import FormControlLabel from '@mui/material/FormControlLabel';
import type { ButtonProps } from '@mui/material';
import CloseIcon from '@mui/icons-material/Close';
import StarIcon from '@mui/icons-material/Star';
import { Image, Wrench, Bot, Search, Check, ChevronDown } from 'lucide-react';

import { useListProviders } from '../../services/providersService';
import { useGetUserTokenUsage } from '../../services/userService';
import { TypesOpenAIModel, TypesProviderEndpoint, TypesModality } from '../../api/api';
import openaiLogo from '../../../assets/img/openai-logo.png'
import togetheraiLogo from '../../../assets/img/together-logo.png'
import vllmLogo from '../../../assets/img/vllm-logo.png'
import helixLogo from '../../assets/helix-logo.webp'
import googleLogo from '../../../assets/img/providers/google.svg'
import anthropicLogo from '../../../assets/img/providers/anthropic.png'
import fireworksLogo from '../../../assets/img/providers/fireworks.png'
import XaiLogo from '../providers/logos/xai';
import DarkDialog from '../dialog/DarkDialog';
import useLightTheme from '../../hooks/useLightTheme';

import { useGetOrgByName } from '../../services/orgService';
import { resolveProviderEndpointRef } from '../../utils/codeAgentProviders';

import useRouter from '../../hooks/useRouter';
import { isLegacyNativeModel, nativeProviderForEndpoint, runtimeForNativeProvider } from '../../utils/nativeModels';
import { useCodeAgentModelCatalogue } from '../../hooks/useCodeAgentModelCatalogue';
import { getProviderEndpointLabel } from '../providers/ProviderEndpointIcon';

interface AdvancedModelPickerProps {
  selectedModelId?: string;
  selectedProvider?: string;
  onSelectModel: (provider: string, model: string) => void;
  buttonProps?: ButtonProps;
  currentType: string; // Model type (chat, image, etc)
  displayMode?: 'full' | 'short'; // Controls how the model name is displayed
  buttonVariant?: 'text' | 'outlined' | 'contained'; // New prop for button variant
  disabled?: boolean; // New prop to disable the picker
  hint?: string; // Optional hint text to display in the dialog
  recommendedModels?: string[]; // List of recommended model IDs to show at the top
  autoSelectFirst?: boolean; // Whether to auto-select first model when none is selected (default: true)
  externalOpen?: boolean; // When true, dialog is controlled externally (no trigger button rendered)
  onExternalClose?: () => void; // Called when the externally-controlled dialog is closed
}

export const ProviderIcon: React.FC<{ provider: TypesProviderEndpoint; size?: number }> = ({ provider, size = 32 }) => {
  if (provider.base_url?.startsWith('https://api.openai.com/')) {
    return <Avatar src={openaiLogo} sx={{ width: size, height: size }} variant="square" />;
  } else if (provider.base_url?.startsWith('https://api.together.xyz/')) {
    return <Avatar src={togetheraiLogo} sx={{ width: size, height: size, bgcolor: '#fff' }} variant="square" />;
  }

  if (provider.base_url?.startsWith('https://generativelanguage.googleapis.com/')) {
    return <Avatar src={googleLogo} sx={{ width: size, height: size }} variant="square" />;
  }

  if (provider.name === 'anthropic' || provider.base_url?.startsWith('https://api.anthropic.com/')) {
    return <Avatar src={anthropicLogo} sx={{ width: size, height: size }} variant="square" />;
  }

  if (provider.base_url?.startsWith('https://api.fireworks.ai/')) {
    return <Avatar src={fireworksLogo} sx={{ width: size, height: size }} variant="square" />;
  }

  if (provider.name === 'xai' || provider.base_url?.startsWith('https://api.x.ai/')) {
    return (
      <Avatar sx={{ width: size, height: size, bgcolor: 'transparent', color: '#fff' }} variant="square">
        <XaiLogo width={size * 0.75} height={size * 0.75} />
      </Avatar>
    );
  }

  // Check provider models, if it has more than 1 and "owned_by" = "vllm", then show vllm logo
  if (provider.available_models && provider.available_models.length > 0 && provider.available_models[0].owned_by === "vllm") {
    return <Avatar src={vllmLogo} sx={{ width: size, height: size, bgcolor: '#fff' }} variant="square" />;
  }

  // If owned by helix, show helix logo
  if (provider.available_models && provider.available_models.length > 0 && provider.available_models[0].owned_by === "helix") {
    return <Avatar src={helixLogo} sx={{ width: size, height: size, bgcolor: '#fff' }} variant="square" />;
  }

  // Default robot head
  return (
    <Avatar sx={{ bgcolor: '#9E9E9E', width: size, height: size }}>
      <Bot size={size * 0.625} />
    </Avatar>
  );  
};

interface ModelWithProvider extends TypesOpenAIModel {
  provider: TypesProviderEndpoint;
  provider_base_url: string;
}

// Returns true if the provider has a real DB-row ID. Env-baked globals
// surface as the sentinel id "-" (or empty); DB-backed providers (whether
// user-private, org-, team- or globally-shared) all have a "pe_..." id.
// We deliberately do NOT key off endpoint_type because a user-created
// provider that the owner has marked as "global" to share across the
// instance still has a stable DB id and must be referenced by id, not by
// its mutable name. The presence of a real id is the only reliable signal
// for "this is a DB row that survives a rename."
const hasRealID = (provider: TypesProviderEndpoint | undefined): boolean => {
  if (!provider) return false;
  const id = provider.id || '';
  return id !== '' && id !== '-';
};

// Returns the stable reference we persist on the agent record for a given
// provider: env-baked globals have no DB row, so we use their canonical
// name (itself immutable). DB-backed providers use their ID, so admin
// renames are a no-op for the agent.
export const providerRef = (provider: TypesProviderEndpoint | undefined): string => {
  if (!provider) return '';
  if (hasRealID(provider)) return provider.id || '';
  return provider.name || '';
};

// Matches a stored agent reference against a provider. Tries ID first
// (current scheme) then falls back to a case-insensitive name match
// (globals + legacy agents stored before the switch to ID-based references).
export const matchesStoredRef = (provider: TypesProviderEndpoint | undefined, storedRef: string | undefined, providers: TypesProviderEndpoint[] = []): boolean => {
  return !!provider && resolveProviderEndpointRef(providers.length ? providers : [provider], storedRef)?.id === provider.id;
};

function fuzzySearch(query: string, models: ModelWithProvider[], modelType: string) {
  return models.filter((model) => {    
    // If provider is togetherai or openai or helix, check model type
    if (model.type && model.type !== "") {
      if (model.provider?.name === "togetherai" || model.provider?.name === "openai" || model.provider?.name === "helix") {
        if (model.type !== modelType) {
          return false;
        }
      }
    }

    // Otherwise it can be a custom vllm/ollama which don't have model types at all
    // Finally, filter by search query against model ID or provider name
    return model.id?.toLowerCase().includes(query.toLowerCase()) || model.provider?.name?.toLowerCase().includes(query.toLowerCase());
  });
}

// Helper function to format context length
const formatContextLength = (length: number | undefined): string | null => {
  if (!length || length <= 0) return null;
  if (length >= 1000000) {
    const millions = Math.round((length / 1000000) * 10) / 10;
    return `${millions}M`;
  }
  if (length >= 1000) {
    return `${Math.ceil(length / 1000)}k`;
  }
  return length.toString();
};

const formatModelPricing = (pricing: TypesOpenAIModel['model_info'] extends infer M ? M extends { pricing?: infer P } ? P : never : never): string[] => {
  if (!pricing) return [];
  const fmt = (rate: string) => {
    const val = parseFloat(rate) * 1_000_000;
    if (!Number.isFinite(val)) return '';
    return val >= 1 ? `$${val.toFixed(2)}` : `$${val.toFixed(2)}`;
  };
  const parts: string[] = [];
  if (pricing.prompt && pricing.completion) {
    parts.push(`${fmt(pricing.prompt)} in / ${fmt(pricing.completion)} out per 1M`);
  } else {
    if (pricing.prompt) parts.push(`${fmt(pricing.prompt)}/M in`);
    if (pricing.completion) parts.push(`${fmt(pricing.completion)}/M out`);
  }
  if (pricing.input_cache_read) parts.push(`${fmt(pricing.input_cache_read)} cache read`);
  if (pricing.input_cache_write) parts.push(`${fmt(pricing.input_cache_write)} cache write`);
  return parts;
};

const getShortModelName = (name: string, displayMode: 'full' | 'short'): string => {
  if (displayMode === 'full') return name;
  
  // Remove everything before the last '/' if it exists
  let shortName = name.split('/').pop() || name;
  
  // Remove 'Meta-' prefix (case insensitive)
  shortName = shortName.replace(/^Meta-/i, '');
  
  // Remove 'Instruct-' suffix (case insensitive)
  shortName = shortName.replace(/-Instruct-?$/i, '');
  
  return shortName;
}



export const AdvancedModelPicker: React.FC<AdvancedModelPickerProps> = ({
  selectedModelId,
  selectedProvider,
  onSelectModel,
  buttonProps,
  currentType,
  displayMode = 'full',
  buttonVariant = 'outlined', // Default to outlined
  disabled = false, // Default to false
  hint,
  recommendedModels = [], // Default to empty array
  autoSelectFirst = true, // Default to true for backward compatibility
  externalOpen,
  onExternalClose,
}) => {
  const router = useRouter()
  const catalogue = useCodeAgentModelCatalogue();
  const lightTheme = useLightTheme();
  const [internalDialogOpen, setInternalDialogOpen] = useState(false);
  const dialogOpen = externalOpen !== undefined ? externalOpen : internalDialogOpen;
  const [searchQuery, setSearchQuery] = useState('');
  const [showOnlyEnabled, setShowOnlyEnabled] = useState(true);
  const [legacyModelsOpen, setLegacyModelsOpen] = useState(false);

  // Track the initially selected model when dialog opens (so it stays at top without jumping)
  const initialSelectedModelRef = useRef<string | undefined>(undefined);

  // Reset state when externally-controlled dialog opens
  useEffect(() => {
    if (externalOpen) {
      setSearchQuery('');
      setLegacyModelsOpen(false);
      initialSelectedModelRef.current = selectedModelId;
    }
  }, [externalOpen]);

  const orgName = router.params.org_id  

  // Get org if orgName is set  
  const { data: org, isLoading: isLoadingOrg } = useGetOrgByName(orgName, orgName !== undefined)  
  
  // Fetch providers and models
  const { data: providers, isLoading: isLoadingProviders } = useListProviders({
    loadModels: true,
    orgId: org?.id,
    enabled: !isLoadingOrg,
  });  

  const { data: tokenUsage, isLoading: isLoadingTokenUsage } = useGetUserTokenUsage();

  // Combine models from all providers
  const allModels: ModelWithProvider[] = useMemo(() => {
    return providers?.flatMap((provider: TypesProviderEndpoint) => 
      (provider.available_models || []).map((model: TypesOpenAIModel): ModelWithProvider => ({
        ...model,
        provider: provider, 
        provider_base_url: provider.base_url || '',
      }))
    ) ?? [];
  }, [providers]);

  // Auto-select first available model when none is selected
  useEffect(() => {
    // For text type, we need to use chat models
    const effectiveType = currentType === "text" ? "chat" : currentType;

    // Select first model if none selected or if current model doesn't match the new type
    if (allModels.length > 0) {
      // If no model is selected, select the first one of the right type (only if autoSelectFirst is enabled)
      if (!selectedModelId && autoSelectFirst) {
        // Try recommended models first, in priority order
        let firstModel: ModelWithProvider | undefined;
        if (recommendedModels.length > 0) {
          for (const recId of recommendedModels) {
            firstModel = allModels.find(model => model.id === recId && model.enabled && model.type === effectiveType);
            if (firstModel) break;
          }
        }
        // Fall back to first available model of the right type
        if (!firstModel) {
          firstModel = allModels.find(model => model.enabled && model.type === effectiveType);
        }
        if (firstModel && firstModel.id) {
          onSelectModel(providerRef(firstModel.provider), firstModel.id);
        }
      }
      // If a model is selected, check if its type matches current type
      else {
        const currentModel = allModels.find(model => model.id === selectedModelId);

        // If current model doesn't match the expected type, select a new one
        if (currentModel && currentModel.type && currentModel.type !== effectiveType) {
          // Try to find a model of the right type from the same provider first
          let newModel = allModels.find(model =>
            model.type === effectiveType &&
            matchesStoredRef(model.provider, selectedProvider, providers || [])
          );

          // If no model found from the same provider, fall back to any provider
          if (!newModel) {
            newModel = allModels.find(model => model.type === effectiveType);
          }

          if (newModel && newModel.id) {
            onSelectModel(providerRef(newModel.provider), newModel.id);
          }
        }
      }
    }
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [allModels, selectedModelId, currentType, autoSelectFirst]);
  

  // Find the full name/ID of the selected model, default if not found or not selected
  const displayModelName = useMemo(() => {
    if (!selectedModelId) return "Select Model";
    const selectedModel = allModels.find(model => model.id === selectedModelId);
    let friendlyName = selectedModel?.id || selectedModelId;
    return friendlyName || "Select Model";
  }, [selectedModelId, allModels]);
  
  // Determine tooltip title based on disabled state - include provider name.
  // Resolve the stored ref (ID or legacy name) against the live providers
  // list so the tooltip shows the current canonical name even after a rename.
  const tooltipTitle = useMemo(() => {
    if (disabled) return "Model selection is disabled";
    const selectedModel = allModels.find(model => model.id === selectedModelId);
    let providerName = selectedModel?.provider?.name;
    if (!providerName && selectedProvider) {
      const matched = resolveProviderEndpointRef(providers || [], selectedProvider);
      providerName = matched?.name || selectedProvider;
    }
    if (providerName) {
      return `${displayModelName} (${providerName})`;
    }
    return displayModelName;
  }, [disabled, displayModelName, allModels, selectedModelId, selectedProvider, providers]);

  // Check if monthly token limit is reached
  const isMonthlyLimitReached = useMemo(() => {
    if (!tokenUsage) return false;

    // If quotas are not enabled, return false
    if (!tokenUsage.quotas_enabled) return false;

    // Otherwise check if usage percentage is >= 100
    return tokenUsage.usage_percentage && tokenUsage.usage_percentage >= 100;
  }, [tokenUsage]);

  // Filter models based on search query and current type
  const filteredModels = useMemo(() => {
    // For text type, we need to use chat models
    const effectiveType = currentType === "text" ? "chat" : currentType;
    let models = fuzzySearch(searchQuery, allModels, effectiveType);

    if (showOnlyEnabled) {
      models = models.filter(model => model.enabled);
    }

    // Sort models: initially selected first, then recommended, then others
    models.sort((a, b) => {
      const initialModel = initialSelectedModelRef.current;

      // Initially selected model always comes first
      if (initialModel) {
        if (a.id === initialModel && b.id !== initialModel) return -1;
        if (b.id === initialModel && a.id !== initialModel) return 1;
      }

      // Then sort by recommended list
      if (recommendedModels.length > 0) {
        const aIndex = recommendedModels.indexOf(a.id || '');
        const bIndex = recommendedModels.indexOf(b.id || '');

        // If both are in recommended list, maintain their order in recommended list
        if (aIndex !== -1 && bIndex !== -1) {
          return aIndex - bIndex;
        }
        // If only one is in recommended list, put it first
        if (aIndex !== -1) return -1;
        if (bIndex !== -1) return 1;
      }

      // If neither is in recommended list, maintain original order
      return 0;
    });

    return models;
  }, [searchQuery, allModels, currentType, showOnlyEnabled, recommendedModels, dialogOpen]);

  const nativeCurrentIds = (model: ModelWithProvider): string[] | undefined => {
    const vendor = nativeProviderForEndpoint(model.provider)
    return vendor ? catalogue.currentModels(runtimeForNativeProvider(vendor)) : undefined
  }
  const currentModels = filteredModels.filter((model) =>
    model.id === selectedModelId
    || !isLegacyNativeModel(model.id || '', nativeCurrentIds(model)))
  const legacyModels = filteredModels.filter((model) =>
    model.id !== selectedModelId
    && isLegacyNativeModel(model.id || '', nativeCurrentIds(model)))
  const displayedModels: Array<ModelWithProvider | null> = searchQuery || legacyModels.length === 0
    ? [...currentModels, ...legacyModels]
    : [...currentModels, null, ...(legacyModelsOpen ? legacyModels : [])]

  const handleOpenDialog = () => {
    setSearchQuery('');
    setLegacyModelsOpen(false);
    // Capture the initially selected model so we can pin it to the top without jumping
    initialSelectedModelRef.current = selectedModelId;
    setInternalDialogOpen(true);
  };

  const handleCloseDialog = () => {
    if (externalOpen !== undefined) {
      onExternalClose?.();
    } else {
      setInternalDialogOpen(false);
    }
  };

  const handleSelectModel = (provider: string, modelId: string) => {
    console.log("selecting model", provider, modelId);
    onSelectModel(provider, modelId);
    handleCloseDialog();
  };

  const isLoading = isLoadingProviders;

  return (
    <>
      {externalOpen === undefined && (
        <Tooltip title={tooltipTitle} placement="top-start">
          {/* Wrap button in a span if disabled to allow tooltip to show */}
          <span
            style={{
              display: buttonProps?.fullWidth ? 'block' : 'inline-block',
              width: buttonProps?.fullWidth ? '100%' : undefined,
              cursor: disabled ? 'not-allowed' : 'pointer',
            }}
          >
            <Button
              variant="text"
              onClick={handleOpenDialog}
              disabled={disabled} // Disable button if picker is disabled
              endIcon={<ChevronDown size={15} style={{ opacity: 0.72 }} />}
              sx={{
                borderRadius: '8px',
                color: lightTheme.textColor,
                textTransform: 'none',
                fontSize: '0.875rem',
                padding: '4px 10px',
                height: '32px',
                minWidth: 'auto',
                maxWidth: buttonProps?.fullWidth ? 'none' : '200px',
                display: 'flex',
                alignItems: 'center',
                justifyContent: buttonProps?.fullWidth ? 'space-between' : undefined,
                border: buttonVariant === 'outlined'
                  ? `1px solid ${lightTheme.isLight ? 'rgba(0,0,0,0.2)' : 'rgba(255,255,255,0.16)'}`
                  : 'none',
                '&:hover': {
                  backgroundColor: lightTheme.isLight ? 'rgba(0,0,0,0.04)' : 'rgba(255,255,255,0.04)',
                  borderColor: lightTheme.isLight ? 'rgba(0,0,0,0.38)' : 'rgba(255,255,255,0.3)',
                },
                // More explicit styling for disabled state if needed
                ...(disabled && {
                  opacity: 0.5, // Example: reduce opacity when disabled
                  pointerEvents: 'none', // Ensure no interaction
                }),
              }}
              {...buttonProps}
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
                {getShortModelName(displayModelName, displayMode)}
              </Typography>
            </Button>
          </span>
        </Tooltip>
      )}

      <DarkDialog
        open={dialogOpen}
        onClose={handleCloseDialog}
        maxWidth="sm"
        fullWidth
        PaperProps={{
          sx: {
            m: { xs: 1.5, sm: 4 },
            width: { xs: 'calc(100% - 24px)', sm: '100%' },
            maxWidth: { xs: '100%', sm: 660 },
            height: 'auto',
            maxHeight: { xs: '82vh', sm: 620 },
            borderRadius: 2,
          },
        }}
      >
        <DialogTitle
          sx={{
            m: 0,
            px: { xs: 2, sm: 2.5 },
            py: 1.75,
            display: 'flex',
            justifyContent: 'space-between',
            alignItems: 'flex-start',
            gap: 1.5,
          }}
        >
          <Box sx={{ minWidth: 0 }}>
            <Typography
              variant="subtitle1"
              component="div"
              sx={{ color: lightTheme.textColor, fontWeight: 600, lineHeight: 1.3 }}
            >
              Select model
            </Typography>
            {hint && (
              <Typography
                variant="caption"
                sx={{ display: 'block', mt: 0.25, color: lightTheme.textColorFaded, fontSize: '0.8125rem' }}
              >
                {hint}
              </Typography>
            )}
          </Box>
          <IconButton
            aria-label="close"
            size="small"
            onClick={handleCloseDialog}
            sx={{ color: lightTheme.textColorFaded, mt: -0.25, mr: -0.5 }}
          >
            <CloseIcon fontSize="small" />
          </IconButton>
        </DialogTitle>

        <DialogContent
          dividers
          sx={{
            px: { xs: 2, sm: 2.5 },
            py: 1.5,
            overflow: 'hidden',
            display: 'flex',
            flexDirection: 'column',
            ...lightTheme.scrollbar,
          }}
        >
          <Stack
            direction={{ xs: 'column', sm: 'row' }}
            spacing={1}
            alignItems={{ xs: 'stretch', sm: 'center' }}
            sx={{ mb: 1.5 }}
          >
            <TextField
              fullWidth
              size="small"
              placeholder="Search models or providers..."
              value={searchQuery}
              onChange={(e) => setSearchQuery(e.target.value)}
              autoFocus
              InputProps={{
                sx: {
                  height: 40,
                  fontSize: '0.875rem',
                  '& .MuiOutlinedInput-notchedOutline': {
                    borderColor: lightTheme.isLight ? 'rgba(0,0,0,0.2)' : 'rgba(255,255,255,0.16)',
                  },
                  '&.Mui-focused .MuiOutlinedInput-notchedOutline': {
                    borderColor: '#3b82f6',
                    borderWidth: '1px',
                  },
                },
                startAdornment: (
                  <InputAdornment position="start">
                    <Search size={16} style={{ opacity: 0.65 }} />
                  </InputAdornment>
                ),
                endAdornment: isLoading ? (
                  <InputAdornment position="end">
                    <CircularProgress size={16} />
                  </InputAdornment>
                ) : null,
              }}
            />

            <Box
              sx={{
                display: 'flex',
                alignItems: 'center',
                justifyContent: { xs: 'space-between', sm: 'flex-end' },
                flexShrink: 0,
              }}
            >
              <Typography
                variant="caption"
                sx={{
                  display: { xs: 'inline', sm: 'none' },
                  color: lightTheme.textColorFaded,
                  fontVariantNumeric: 'tabular-nums',
                }}
              >
                {filteredModels.length} {filteredModels.length === 1 ? 'model' : 'models'}
              </Typography>
              <Tooltip title="Show only enabled models" placement="left">
                <FormControlLabel
                  control={
                    <Switch
                      checked={showOnlyEnabled}
                      onChange={(e) => setShowOnlyEnabled(e.target.checked)}
                      size="small"
                    />
                  }
                  label={
                    <Typography variant="caption" sx={{ whiteSpace: 'nowrap', color: lightTheme.textColorFaded }}>
                      Enabled only
                    </Typography>
                  }
                  sx={{
                    m: 0,
                    gap: 0.75,
                    flexShrink: 0,
                  }}
                />
              </Tooltip>
            </Box>
          </Stack>

          <List
            disablePadding
            sx={{
              ...lightTheme.scrollbar,
              overflow: 'auto',
              flexGrow: 1,
              pr: 0,
              overscrollBehavior: 'contain',
              pb: 0.5,
            }}
          >
            {isLoading && filteredModels.length === 0 && (
              <Box sx={{ display: 'flex', justifyContent: 'center', p: 3 }}>
                <CircularProgress size={24} />
              </Box>
            )}
            {!isLoading && displayedModels.map((model) => {
              if (!model) {
                return (
                  <Button
                    key="legacy-models"
                    fullWidth
                    aria-expanded={legacyModelsOpen}
                    aria-label={`${legacyModelsOpen ? 'Hide' : 'Show'} Legacy models`}
                    onClick={() => setLegacyModelsOpen((open) => !open)}
                    endIcon={(
                      <ChevronDown
                        size={16}
                        style={{
                          transform: legacyModelsOpen ? 'rotate(180deg)' : undefined,
                          transition: 'transform 120ms ease',
                        }}
                      />
                    )}
                    sx={{
                      justifyContent: 'space-between',
                      color: 'text.secondary',
                      textTransform: 'none',
                      fontSize: '0.8125rem',
                      px: 1.5,
                      py: 1,
                      mt: 1,
                      pt: 1.25,
                      borderTop: '1px solid',
                      borderColor: lightTheme.isLight ? 'rgba(0,0,0,0.08)' : 'rgba(255,255,255,0.08)',
                      borderRadius: 0,
                    }}
                  >
                    Legacy models ({legacyModels.length})
                  </Button>
                )
              }
              const formattedContextLength = formatContextLength(model.context_length);
              const isDisabled = !model.enabled;
              const isRecommended = recommendedModels.includes(model.id || '');
              const isSelected = model.id === selectedModelId && !isModelDisabledForSelected(model);
              const isGlobalProvider = model.provider?.endpoint_type === 'global';
              const isGlobalProviderDisabled = isGlobalProvider && isMonthlyLimitReached;
              const isModelDisabled = Boolean(isDisabled || isGlobalProviderDisabled);
              const providerLabel = getProviderEndpointLabel(model.provider, org?.display_name || org?.name);
              const hasVision = Boolean(model.model_info?.input_modalities?.includes(TypesModality.ModalityImage));
              const hasTools = Boolean(model.model_info?.supported_parameters?.includes('tools'));
              const pricingParts = !isModelDisabled && model.provider.billing_enabled
                ? formatModelPricing(model.model_info?.pricing)
                : [];

              function isModelDisabledForSelected(candidate: ModelWithProvider) {
                return Boolean(!candidate.enabled || (candidate.provider?.endpoint_type === 'global' && isMonthlyLimitReached));
              }

              const listItemContent = (
                <ListItem
                  aria-label={`Select ${model.id || 'Unnamed Model'} from ${providerLabel}`}
                  onClick={() => !isModelDisabled && model.id && handleSelectModel(providerRef(model.provider), model.id)}
                  disabled={isModelDisabled}
                  sx={{
                    px: { xs: 1.25, sm: 1.5 },
                    py: 1.25,
                    borderRadius: 1.5,
                    mb: 0.5,
                    border: '1px solid',
                    borderColor: isSelected
                      ? (lightTheme.isLight ? 'rgba(14,116,144,0.35)' : 'rgba(255,255,255,0.16)')
                      : 'transparent',
                    backgroundColor: isSelected
                      ? (lightTheme.isLight ? 'rgba(14,116,144,0.08)' : 'rgba(255,255,255,0.06)')
                      : 'transparent',
                    '&:hover': {
                      backgroundColor: isModelDisabled
                        ? 'transparent'
                        : isSelected
                          ? (lightTheme.isLight ? 'rgba(14,116,144,0.12)' : 'rgba(255,255,255,0.08)')
                          : (lightTheme.isLight ? 'rgba(0,0,0,0.04)' : 'rgba(255,255,255,0.04)'),
                    },
                    display: { xs: 'flex', sm: 'grid' },
                    flexDirection: { xs: 'column', sm: undefined },
                    gridTemplateColumns: { sm: '28px minmax(0, 1fr) auto' },
                    alignItems: { xs: 'stretch', sm: 'center' },
                    columnGap: { sm: 1.5 },
                    rowGap: { xs: 0.5, sm: 0 },
                    opacity: isModelDisabled ? 0.5 : 1,
                    cursor: isModelDisabled ? 'not-allowed' : 'pointer',
                  }}
                >
                  {/* Desktop Col 1: Uniform rounded provider tile */}
                  <Box
                    sx={{
                      display: { xs: 'none', sm: 'flex' },
                      alignItems: 'center',
                      justifyContent: 'center',
                      width: 28,
                      height: 28,
                      p: 0.6,
                      borderRadius: 1,
                      bgcolor: lightTheme.isLight ? 'rgba(0,0,0,0.04)' : 'rgba(255,255,255,0.06)',
                      border: '1px solid',
                      borderColor: lightTheme.isLight ? 'rgba(0,0,0,0.08)' : 'rgba(255,255,255,0.08)',
                      overflow: 'hidden',
                      flexShrink: 0,
                    }}
                  >
                    <ProviderIcon provider={model.provider} size={16} />
                  </Box>

                  {/* Primary content (full width on phone, Col 2 on desktop) */}
                  <Box sx={{ minWidth: 0, flex: 1 }}>
                    <Box sx={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 1 }}>
                      <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, minWidth: 0, flex: 1 }}>
                        <Box
                          sx={{
                            display: { xs: 'flex', sm: 'none' },
                            alignItems: 'center',
                            justifyContent: 'center',
                            width: 22,
                            height: 22,
                            p: 0.45,
                            borderRadius: 0.75,
                            bgcolor: lightTheme.isLight ? 'rgba(0,0,0,0.04)' : 'rgba(255,255,255,0.06)',
                            border: '1px solid',
                            borderColor: lightTheme.isLight ? 'rgba(0,0,0,0.08)' : 'rgba(255,255,255,0.08)',
                            overflow: 'hidden',
                            flexShrink: 0,
                          }}
                        >
                          <ProviderIcon provider={model.provider} size={13} />
                        </Box>
                        <Typography
                          variant="body2"
                          component="span"
                          sx={{
                            fontWeight: 600,
                            fontSize: '0.875rem',
                            color: isModelDisabled ? lightTheme.textColorFaded : lightTheme.textColor,
                            overflow: 'hidden',
                            textOverflow: 'ellipsis',
                            whiteSpace: 'nowrap',
                          }}
                        >
                          {model.id || 'Unnamed Model'}
                        </Typography>
                        {isRecommended && (
                          <Tooltip title="Recommended model">
                            <StarIcon sx={{ fontSize: 15, color: 'warning.main', flexShrink: 0 }} />
                          </Tooltip>
                        )}
                      </Box>

                      {/* Mobile context + reserved 18px active check slot on Row 1 */}
                      <Box sx={{ display: { xs: 'inline-flex', sm: 'none' }, alignItems: 'center', gap: 0.75, flexShrink: 0 }}>
                        {formattedContextLength && (
                          <Typography
                            variant="caption"
                            sx={{
                              color: lightTheme.isLight ? 'text.secondary' : '#a1a1aa',
                              fontVariantNumeric: 'tabular-nums',
                              fontSize: '0.75rem',
                            }}
                          >
                            {formattedContextLength} ctx
                          </Typography>
                        )}
                        <Box sx={{ width: 18, display: 'flex', justifyContent: 'center', flexShrink: 0 }}>
                          {isSelected && <Check size={15} style={{ color: '#3b82f6' }} />}
                        </Box>
                      </Box>
                    </Box>

                    <Typography
                      variant="caption"
                      component="div"
                      sx={{
                        color: lightTheme.textColorFaded,
                        fontSize: '0.75rem',
                        lineHeight: 1.35,
                        mt: 0.25,
                        display: '-webkit-box',
                        WebkitLineClamp: 2,
                        WebkitBoxOrient: 'vertical',
                        overflow: 'hidden',
                      }}
                    >
                      <Box component="span" sx={{ fontWeight: 500, color: lightTheme.isLight ? 'text.primary' : '#c4c4cc' }}>
                        {providerLabel}
                      </Box>
                      {model.description ? ` · ${model.description}` : ''}
                    </Typography>

                    {(pricingParts.length > 0 || hasVision || hasTools) && (
                      <Box
                        sx={{
                          display: 'flex',
                          alignItems: 'center',
                          justifyContent: 'space-between',
                          gap: 1,
                          mt: 0.35,
                          flexWrap: 'wrap',
                        }}
                      >
                        {pricingParts.length > 0 ? (
                          <Typography
                            variant="caption"
                            component="span"
                            sx={{
                              color: lightTheme.isLight ? 'text.primary' : '#d4d4d8',
                              fontSize: '0.75rem',
                              fontVariantNumeric: 'tabular-nums',
                            }}
                          >
                            {pricingParts.join(' · ')}
                          </Typography>
                        ) : (
                          <Typography
                            variant="caption"
                            component="span"
                            sx={{
                              color: lightTheme.textColorFaded,
                              fontSize: '0.72rem',
                            }}
                          >
                            Included
                          </Typography>
                        )}

                        {/* Mobile capability icons on Row 3 */}
                        <Box sx={{ display: { xs: 'inline-flex', sm: 'none' }, alignItems: 'center', gap: 0.75, color: lightTheme.textColorFaded }}>
                          {hasVision && (
                            <Tooltip title="Supports vision">
                              <Box component="span" sx={{ display: 'inline-flex' }} aria-label="Supports vision">
                                <Image size={14} />
                              </Box>
                            </Tooltip>
                          )}
                          {hasTools && (
                            <Tooltip title="Supports tool use">
                              <Box component="span" sx={{ display: 'inline-flex' }} aria-label="Supports tool use">
                                <Wrench size={14} />
                              </Box>
                            </Tooltip>
                          )}
                        </Box>
                      </Box>
                    )}
                  </Box>

                  {/* Desktop Col 3: Fixed-slot monochrome capability icons + right-aligned tabular context + check slot */}
                  <Box
                    sx={{
                      display: { xs: 'none', sm: 'grid' },
                      gridTemplateColumns: '20px 20px minmax(64px, auto) 18px',
                      alignItems: 'center',
                      columnGap: 0.75,
                      color: lightTheme.textColorFaded,
                      flexShrink: 0,
                    }}
                  >
                    <Box sx={{ display: 'flex', justifyContent: 'center' }}>
                      {hasVision && (
                        <Tooltip title="Supports vision">
                          <Box component="span" sx={{ display: 'inline-flex', opacity: 0.85 }} aria-label="Supports vision">
                            <Image size={15} />
                          </Box>
                        </Tooltip>
                      )}
                    </Box>
                    <Box sx={{ display: 'flex', justifyContent: 'center' }}>
                      {hasTools && (
                        <Tooltip title="Supports tool use">
                          <Box component="span" sx={{ display: 'inline-flex', opacity: 0.85 }} aria-label="Supports tool use">
                            <Wrench size={15} />
                          </Box>
                        </Tooltip>
                      )}
                    </Box>
                    <Box sx={{ display: 'flex', justifyContent: 'flex-end' }}>
                      {formattedContextLength && (
                        <Tooltip title="Context window">
                          <Typography
                            variant="caption"
                            sx={{
                              fontVariantNumeric: 'tabular-nums',
                              color: lightTheme.isLight ? 'text.secondary' : '#a1a1aa',
                              fontSize: '0.75rem',
                              textAlign: 'right',
                              whiteSpace: 'nowrap',
                            }}
                          >
                            {formattedContextLength} ctx
                          </Typography>
                        </Tooltip>
                      )}
                    </Box>
                    <Box sx={{ display: 'flex', justifyContent: 'center' }}>
                      {isSelected && <Check size={15} style={{ color: '#3b82f6' }} />}
                    </Box>
                  </Box>
                </ListItem>
              );

              const itemKey = `${model.provider.name}-${model.id}`;

              if (isModelDisabled) {
                let disabledReason = '';
                if (isGlobalProviderDisabled) {
                  disabledReason = 'Monthly token limit reached. Upgrade your plan to increase your limit.';
                } else if (isDisabled) {
                  disabledReason = 'This model is not enabled for you';
                }

                return (
                  <Tooltip
                    title={disabledReason}
                    placement="top"
                    key={itemKey}
                  >
                    {listItemContent}
                  </Tooltip>
                );
              }

              return <React.Fragment key={itemKey}>{listItemContent}</React.Fragment>;
            })}
            {!isLoading && filteredModels.length === 0 && searchQuery && (
              <Box sx={{ p: 2, textAlign: 'center' }}>
                <Typography sx={{ color: lightTheme.textColorFaded }}>
                  No models found matching "{searchQuery}"
                </Typography>
              </Box>
            )}
             {!isLoading && filteredModels.length === 0 && !searchQuery && (
              <Box sx={{ p: 2, textAlign: 'center' }}>
                <Typography sx={{ color: lightTheme.textColorFaded }}>
                  No {showOnlyEnabled ? 'enabled ' : ''}chat models available or still loading.
                </Typography>
              </Box>
            )}
          </List>
        </DialogContent>
      </DarkDialog>
    </>
  );
};

export default AdvancedModelPicker;
