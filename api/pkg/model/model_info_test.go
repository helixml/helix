package model

import (
	"context"
	"strings"
	"testing"

	"github.com/helixml/helix/api/pkg/pricing"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestModelCatalogProviderPricing(t *testing.T) {
	b, err := NewBaseModelInfoProvider()
	require.NoError(t, err)

	for _, tt := range []struct {
		label              string
		request            ModelInfoRequest
		provider, id, rate string
	}{
		{"Google SDK ID", ModelInfoRequest{Provider: "google", Model: "models/gemini-2.5-flash"}, "google", "gemini-2.5-flash", "0.0000025"},
		{"Provider resolved by URL", ModelInfoRequest{Provider: "custom", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai/", Model: "google/gemini-2.5-flash"}, "google", "gemini-2.5-flash", "0.0000025"},
		{"Direct Claude", ModelInfoRequest{Provider: "anthropic", Model: "anthropic/claude-opus-4.6"}, "anthropic", "claude-opus-4-6", "0.000025"},
		{"Bedrock regional price", ModelInfoRequest{Provider: "amazon-bedrock", Model: "eu.anthropic.claude-opus-4-6-v1"}, "amazon-bedrock", "eu.anthropic.claude-opus-4-6-v1", "0.0000275"},
		{"OpenRouter bare ID", ModelInfoRequest{Provider: "openrouter", Model: "qwen3.8-27b"}, "openrouter", "qwen/qwen3.8-27b", "0.00000196"},
		{"OpenRouter qualified ID", ModelInfoRequest{Provider: "openrouter", Model: "qwen/qwen3.8-27b"}, "openrouter", "qwen/qwen3.8-27b", "0.00000196"},
	} {
		t.Run(tt.label, func(t *testing.T) {
			info, err := b.GetModelInfo(context.Background(), &tt.request)
			require.NoError(t, err)
			assert.Equal(t, tt.provider, info.ProviderSlug)
			assert.Equal(t, tt.id, info.ProviderModelID)
			assert.Equal(t, tt.rate, info.Pricing.Completion)
		})
	}
}

func TestModelsDevMapping(t *testing.T) {
	catalog, err := parseModelsDev([]byte(`{
		"example": {"models": {
			"priced": {
				"name": "Priced", "canonical_model_id": "lab/author-model",
				"modalities": {"input":["text","image","pdf"],"output":["text"]},
				"limit":{"context":1000000,"output":128000},
				"reasoning":true,"tool_call":true,"structured_output":true,
				"reasoning_options":[{"type":"budget_tokens"},{"type":"effort","values":["low","high"]}],
				"cost":{"input":2.5,"output":15,"cache_read":0,"cache_write":3.125}
			},
			"unpriced": {"name":"Unpriced","cost":{"output":1}},
			"free": {"name":"Free","cost":{"input":0,"output":0}}
		}},
		"another": {"models": {"unpriced": {"name":"Unpriced elsewhere","cost":{"input":2,"output":4}}}}
	}`))
	require.NoError(t, err)
	b := &BaseModelInfoProvider{}
	b.catalog.Store(catalog)

	info, err := b.GetModelInfo(context.Background(), &ModelInfoRequest{Provider: "example", Model: "lab/author-model"})
	require.NoError(t, err)
	assert.Equal(t, "lab", info.Author)
	assert.Equal(t, "priced", info.ProviderModelID)
	assert.Equal(t, []types.Modality{types.ModalityText, types.ModalityImage, types.ModalityFile}, info.InputModalities)
	assert.Equal(t, []types.Modality{types.ModalityText}, info.OutputModalities)
	assert.Equal(t, 1_000_000, info.ContextLength)
	assert.Equal(t, 128_000, info.MaxCompletionTokens)
	assert.Equal(t, []string{"low", "high"}, info.SupportedReasoningEfforts)
	assert.True(t, info.SupportsReasoningEffort)
	assert.True(t, info.SupportsReasoning)
	assert.Contains(t, info.SupportedParameters, "tools")
	assert.Equal(t, "0", info.Pricing.InputCacheRead)
	cost, err := pricing.CalculateTokenPrice(info, pricing.TokenUsage{
		PromptTokens: 100, CompletionTokens: 20, CacheReadTokens: 10, CacheWriteTokens: 8,
	})
	require.NoError(t, err)
	assert.InDelta(t, 0.00053, cost.Total(), 1e-12)

	_, err = b.GetModelInfo(context.Background(), &ModelInfoRequest{Provider: "example", Model: "unpriced"})
	require.Error(t, err)

	info, err = b.GetModelInfo(context.Background(), &ModelInfoRequest{Provider: "example", Model: "free"})
	require.NoError(t, err)
	assert.Equal(t, "0", info.Pricing.Prompt)
	assert.Empty(t, info.Pricing.InputCacheRead)
}

func TestAnthropicSubscriptionAliases(t *testing.T) {
	b, err := NewBaseModelInfoProvider()
	require.NoError(t, err)

	latest, err := b.GetModelInfo(context.Background(), &ModelInfoRequest{Provider: "anthropic", Model: "opus"})
	require.NoError(t, err)
	assert.Equal(t, "anthropic", latest.ProviderSlug)
	assert.True(t, strings.HasPrefix(latest.ProviderModelID, "claude-opus-"))
	assert.NotEmpty(t, latest.Pricing.Prompt)

	for _, alias := range []string{"opus[1m]", "claude-subscription"} {
		info, err := b.GetModelInfo(context.Background(), &ModelInfoRequest{Provider: "anthropic", Model: alias})
		require.NoError(t, err)
		assert.Equal(t, latest, info)
	}
}

func TestGPT56FamilySupportsNoneReasoningEffort(t *testing.T) {
	provider, err := NewBaseModelInfoProvider()
	require.NoError(t, err)

	for _, id := range []string{"gpt-5.6-luna", "gpt-5.6-sol", "gpt-5.6-terra"} {
		info, err := provider.GetModelInfo(context.Background(), &ModelInfoRequest{Provider: "openai", Model: id})
		require.NoError(t, err)
		assert.Contains(t, info.SupportedReasoningEfforts, "none", id)
		assert.True(t, info.SupportsReasoningEffort, id)
		assert.Equal(t, "medium", info.DefaultReasoningEffort, id)
	}

	info, err := provider.GetModelInfo(context.Background(), &ModelInfoRequest{Provider: "openai", Model: "o3"})
	require.NoError(t, err)
	assert.NotContains(t, info.SupportedReasoningEfforts, "none")
}

func Test_NormalizeModelID(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		// Plain Anthropic ids stay put.
		{"claude-sonnet-4-6", "claude-sonnet-4-6"},
		{"claude-opus-4-7", "claude-opus-4-7"},
		// Bedrock region prefixes get stripped.
		{"eu.anthropic.claude-sonnet-4-6", "claude-sonnet-4-6"},
		{"anthropic.claude-opus-4-6-v1", "claude-opus-4-6"},
		{"us.anthropic.claude-opus-4-1-20250805-v1:0", "claude-opus-4-1-20250805"},
		{"global.anthropic.claude-opus-4-6-v1", "claude-opus-4-6"},
		{"apac.anthropic.claude-haiku-4-5-20251001-v1", "claude-haiku-4-5-20251001"},
		// Bedrock version suffixes.
		{"claude-opus-4-7-v1:0", "claude-opus-4-7"},
		{"claude-opus-4-7-v1", "claude-opus-4-7"},
		// Vertex @-date syntax becomes hyphenated.
		{"claude-3-7-sonnet@20250219", "claude-3-7-sonnet-20250219"},
		{"claude-sonnet-4-5@20250929", "claude-sonnet-4-5-20250929"},
		// Things we should NOT strip.
		{"gpt-4o-mini", "gpt-4o-mini"},
		{"o3", "o3"},
		{"models/gemini-2.0-flash-001", "models/gemini-2.0-flash-001"},
	}
	for _, c := range cases {
		got := normalizeModelID(c.in)
		assert.Equal(t, c.want, got, "normalizeModelID(%q)", c.in)
	}
}
