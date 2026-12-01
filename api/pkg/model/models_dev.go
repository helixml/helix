package model

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/helixml/helix/api/pkg/types"
)

type modelsDevProvider struct {
	API    string                    `json:"api"`
	Models map[string]modelsDevModel `json:"models"`
}

type modelsDevModel struct {
	Name             string `json:"name"`
	Description      string `json:"description"`
	CanonicalModelID string `json:"canonical_model_id"`
	Reasoning        bool   `json:"reasoning"`
	ToolCall         bool   `json:"tool_call"`
	Temperature      bool   `json:"temperature"`
	StructuredOutput bool   `json:"structured_output"`
	Modalities       struct {
		Input  []types.Modality `json:"input"`
		Output []types.Modality `json:"output"`
	} `json:"modalities"`
	Limit struct {
		Context int `json:"context"`
		Output  int `json:"output"`
	} `json:"limit"`
	ReasoningOptions []struct {
		Type   string   `json:"type"`
		Values []string `json:"values"`
	} `json:"reasoning_options"`
	Cost struct {
		Input      *float64 `json:"input"`
		Output     *float64 `json:"output"`
		CacheRead  *float64 `json:"cache_read"`
		CacheWrite *float64 `json:"cache_write"`
		Reasoning  *float64 `json:"reasoning"`
		InputAudio *float64 `json:"input_audio"`
	} `json:"cost"`
}

// These providers use SDK defaults and omit their API URLs from the catalogue.
var modelsDevDefaultURLs = map[string]string{
	"anthropic":  "https://api.anthropic.com",
	"google":     "https://generativelanguage.googleapis.com/v1beta",
	"groq":       "https://api.groq.com/openai/v1",
	"openai":     "https://api.openai.com/v1",
	"togetherai": "https://api.together.xyz/v1",
	"xai":        "https://api.x.ai/v1",
}

func parseModelsDev(data []byte) (*modelCatalog, error) {
	var providers map[string]modelsDevProvider
	if err := json.Unmarshal(data, &providers); err != nil {
		return nil, fmt.Errorf("decode models.dev catalogue: %w", err)
	}

	catalog := &modelCatalog{
		providers: make(map[string]map[string]*types.ModelInfo, len(providers)),
		byURL:     make(map[string]string),
		unscoped:  make(map[string]*types.ModelInfo),
		aliases:   make(map[string]*types.ModelInfo),
	}
	unscopedRanks := make(map[string]int)
	pricedModels := 0
	for _, provider := range slices.Sorted(maps.Keys(providers)) {
		entry := providers[provider]
		baseURL := entry.API
		if baseURL == "" {
			baseURL = modelsDevDefaultURLs[provider]
		}
		if baseURL != "" {
			catalog.byURL[normalizeProviderURL(baseURL)] = provider
		}

		index := make(map[string]*types.ModelInfo, len(entry.Models))
		catalog.providers[provider] = index
		ids := slices.Sorted(maps.Keys(entry.Models))
		for _, id := range ids {
			m := entry.Models[id]
			// Billing callers treat a resolved model as priceable. Zero rates
			// are valid, while absent rates leave pricing unknown.
			if id == "" || m.Name == "" || m.Cost.Input == nil || m.Cost.Output == nil ||
				*m.Cost.Input < 0 || *m.Cost.Output < 0 {
				continue
			}
			index[id] = m.modelInfo(provider, id)
			pricedModels++
		}
		for _, id := range ids {
			info := index[id]
			if info == nil || info.ProviderModelID != id {
				continue
			}
			firstParty := provider == info.Author && (entry.Models[id].CanonicalModelID != "" || modelsDevDefaultURLs[provider] != "")
			for _, key := range []string{id, info.Slug, modelLookupKey(id), modelLookupKey(info.Slug)} {
				if _, exists := index[key]; !exists {
					index[key] = info
				}

				// Reference pricing prefers the author, OpenRouter, then
				// third-party listings with an exact ID over aliases.
				rank := 1
				switch {
				case firstParty:
					rank = 4
				case provider == "openrouter":
					rank = 3
				case key == id:
					rank = 2
				}
				switch {
				case rank > unscopedRanks[key]:
					catalog.unscoped[key] = info
					unscopedRanks[key] = rank
				case rank == unscopedRanks[key] && rank <= 2:
					if previous := catalog.unscoped[key]; previous != nil && previous.Slug != info.Slug {
						delete(catalog.unscoped, key)
					}
				}
			}
			if provider == "anthropic" {
				updateAnthropicAlias(catalog.aliases, info)
			}
		}
	}
	if pricedModels == 0 {
		return nil, fmt.Errorf("models.dev catalogue contains no priced models")
	}
	return catalog, nil
}

func updateAnthropicAlias(aliases map[string]*types.ModelInfo, info *types.ModelInfo) {
	family, major, minor, ok := anthropicFamilyVersion(info.ProviderModelID)
	if !ok {
		return
	}
	current := aliases[family]
	if current == nil {
		aliases[family] = info
		return
	}
	_, currentMajor, currentMinor, _ := anthropicFamilyVersion(current.ProviderModelID)
	if major > currentMajor || major == currentMajor && minor > currentMinor {
		aliases[family] = info
	}
}

func (m modelsDevModel) modelInfo(provider, id string) *types.ModelInfo {
	slug := m.CanonicalModelID
	if slug == "" {
		slug = id
		if !strings.Contains(id, "/") {
			slug = provider + "/" + id
		}
	}
	author, _, _ := strings.Cut(slug, "/")
	info := &types.ModelInfo{
		ProviderSlug:        provider,
		ProviderModelID:     id,
		Slug:                slug,
		Permaslug:           slug,
		Name:                m.Name,
		Author:              author,
		Description:         m.Description,
		InputModalities:     modelsDevModalities(m.Modalities.Input),
		OutputModalities:    modelsDevModalities(m.Modalities.Output),
		ContextLength:       m.Limit.Context,
		MaxCompletionTokens: m.Limit.Output,
		SupportsReasoning:   m.Reasoning,
		Pricing: types.Pricing{
			Prompt:            modelsDevTokenPrice(m.Cost.Input),
			Completion:        modelsDevTokenPrice(m.Cost.Output),
			InputCacheRead:    modelsDevTokenPrice(m.Cost.CacheRead),
			InputCacheWrite:   modelsDevTokenPrice(m.Cost.CacheWrite),
			InternalReasoning: modelsDevTokenPrice(m.Cost.Reasoning),
			Audio:             modelsDevTokenPrice(m.Cost.InputAudio),
		},
	}

	if m.ToolCall {
		info.SupportedParameters = append(info.SupportedParameters, "tools", "tool_choice")
	}
	if m.StructuredOutput {
		info.SupportedParameters = append(info.SupportedParameters, "response_format", "structured_outputs")
	}
	if m.Temperature {
		info.SupportedParameters = append(info.SupportedParameters, "temperature")
	}
	for _, option := range m.ReasoningOptions {
		if option.Type == "effort" && len(option.Values) > 0 {
			info.SupportsReasoningEffort = true
			info.SupportedReasoningEfforts = option.Values
			info.SupportedParameters = append(info.SupportedParameters, "reasoning_effort")
			break
		}
	}
	return info
}

func modelsDevModalities(modalities []types.Modality) []types.Modality {
	for i, modality := range modalities {
		if modality == "pdf" {
			modalities[i] = types.ModalityFile
		}
	}
	return modalities
}

func modelsDevTokenPrice(perMillion *float64) string {
	if perMillion == nil {
		return ""
	}
	return strconv.FormatFloat(*perMillion/1_000_000, 'f', -1, 64)
}
