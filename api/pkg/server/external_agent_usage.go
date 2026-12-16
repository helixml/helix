package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	external_agent "github.com/helixml/helix/api/pkg/external-agent"
	openailogger "github.com/helixml/helix/api/pkg/openai/logger"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
)

type acpTurnUsage struct {
	TotalTokens       int `json:"total_tokens"`
	InputTokens       int `json:"input_tokens"`
	OutputTokens      int `json:"output_tokens"`
	CachedReadTokens  int `json:"cached_read_tokens"`
	CachedWriteTokens int `json:"cached_write_tokens"`
}

type acpContextUsage struct {
	UsedTokens int `json:"used_tokens"`
	MaxTokens  int `json:"max_tokens"`
}

func decodeACPTurnUsage(syncMsg *types.SyncMessage) (acpTurnUsage, bool, error) {
	var usage acpTurnUsage
	rawUsage := syncMsg.Data["usage"]
	if rawUsage == nil {
		return usage, false, nil
	}
	encoded, err := json.Marshal(rawUsage)
	if err != nil {
		return usage, false, fmt.Errorf("failed to encode ACP usage: %w", err)
	}
	if err := json.Unmarshal(encoded, &usage); err != nil {
		return usage, false, fmt.Errorf("failed to decode ACP usage: %w", err)
	}
	return usage, true, nil
}

func applyACPInteractionUsage(interaction *types.Interaction, syncMsg *types.SyncMessage) error {
	usage, usageKnown, err := decodeACPTurnUsage(syncMsg)
	if err != nil {
		return err
	}
	if usageKnown {
		interaction.Usage.PromptTokens = usage.InputTokens
		interaction.Usage.CompletionTokens = usage.OutputTokens
		interaction.Usage.TotalTokens = usage.TotalTokens
	}

	rawContextUsage := syncMsg.Data["context_usage"]
	if rawContextUsage != nil {
		encoded, err := json.Marshal(rawContextUsage)
		if err != nil {
			return fmt.Errorf("failed to encode ACP context usage: %w", err)
		}
		var contextUsage acpContextUsage
		if err := json.Unmarshal(encoded, &contextUsage); err != nil {
			return fmt.Errorf("failed to decode ACP context usage: %w", err)
		}
		if contextUsage.UsedTokens >= 0 && contextUsage.MaxTokens > 0 {
			interaction.Usage.ContextTokens = contextUsage.UsedTokens
			interaction.Usage.ContextLength = contextUsage.MaxTokens
		}
	}

	return nil
}

// applyACPTotalProcessedUsage records the cumulative number of tokens the
// harness has processed across turns in this Helix session. ACP exposes the
// active context window and the completed turn separately, so Helix derives
// the cumulative value from its durable interaction history.
func (s *HelixAPIServer) applyACPTotalProcessedUsage(ctx context.Context, interaction *types.Interaction) error {
	if interaction == nil || interaction.Usage.TotalTokens <= 0 {
		return nil
	}
	interactions, _, err := s.Store.ListInteractions(ctx, &types.ListInteractionsQuery{
		SessionID:    interaction.SessionID,
		GenerationID: interaction.GenerationID,
		PerPage:      10_000,
	})
	if err != nil {
		return fmt.Errorf("failed to list interactions for cumulative ACP usage: %w", err)
	}
	total := interaction.Usage.TotalTokens
	for _, prior := range interactions {
		if prior == nil || prior.ID == interaction.ID || prior.State != types.InteractionStateComplete {
			continue
		}
		total += prior.Usage.TotalTokens
	}
	interaction.Usage.TotalProcessedTokens = total
	return nil
}

func (s *HelixAPIServer) recordACPUsage(
	ctx context.Context,
	session *types.Session,
	interaction *types.Interaction,
	syncMsg *types.SyncMessage,
) error {
	usage, usageKnown, err := decodeACPTurnUsage(syncMsg)
	if err != nil {
		return err
	}
	agentName, _ := syncMsg.Data["agent_name"].(string)

	snapshot := interaction.CodeAgentConfigSnapshot
	if snapshot == nil {
		if session.Metadata.SpecTaskID != "" {
			log.Warn().
				Str("session_id", session.ID).
				Str("interaction_id", interaction.ID).
				Msg("Skipping ACP usage attribution without dispatch-time spec-task snapshot")
			return nil
		}
		var err error
		snapshot, err = s.codeAgentConfigSnapshot(ctx, session)
		if err != nil {
			return err
		}
	}
	if snapshot == nil || !snapshot.CredentialType.IsSubscription() {
		return nil
	}

	if !usageKnown {
		// The turn still gets a metric row (request counts stay accurate), but
		// token totals will read zero. The usual cause is a Zed build predating
		// the `usage` field on message_completed — see sandbox-versions.txt.
		log.Warn().
			Str("session_id", session.ID).
			Str("interaction_id", interaction.ID).
			Str("agent_name", agentName).
			Str("code_agent_runtime", string(snapshot.Runtime)).
			Msg("ACP turn completed without usage data; recording metric with usage_known=false")
	}
	durationMs := interaction.DurationMs
	if durationMs == 0 && !interaction.Created.IsZero() && !interaction.Completed.IsZero() {
		durationMs = int(interaction.Completed.Sub(interaction.Created).Milliseconds())
	}

	_, err = openailogger.NewUsageLogger(s.Controller.Options.Store).CreateUsageMetric(ctx, &types.UsageMetric{
		OrganizationID:   session.OrganizationID,
		AppID:            snapshot.AppID,
		UserID:           session.Owner,
		InteractionID:    interaction.ID,
		SessionID:        session.ID,
		CodeAgentRuntime: snapshot.Runtime,
		ProjectID:        session.ProjectID,
		SpecTaskID:       session.Metadata.SpecTaskID,
		Provider:         snapshot.Provider,
		Model:            snapshot.Model,
		Source:           types.UsageMetricSourceACP,
		SourceID:         session.ID + ":" + interaction.ID,
		UsageKnown:       usageKnown,
		PromptTokens:     usage.InputTokens,
		CompletionTokens: usage.OutputTokens,
		TotalTokens:      usage.TotalTokens,
		CacheReadTokens:  usage.CachedReadTokens,
		CacheWriteTokens: usage.CachedWriteTokens,
		DurationMs:       durationMs,
	})
	if err != nil {
		return fmt.Errorf("failed to record ACP usage: %w", err)
	}
	return nil
}

// codeAgentConfigSnapshot resolves the effective configuration for the next
// ACP turn. SpecTask configuration is authoritative because a task can switch
// models or coding agents without replacing its Helix session.
func (s *HelixAPIServer) codeAgentConfigSnapshot(ctx context.Context, session *types.Session) (*types.InteractionCodeAgentConfigSnapshot, error) {
	if session == nil {
		return nil, fmt.Errorf("session is required for ACP usage attribution")
	}

	appID := session.ParentApp
	var task *types.SpecTask
	if session.Metadata.SpecTaskID == "" && session.Metadata.CodeAgentConfig != nil {
		config := session.Metadata.CodeAgentConfig
		return &types.InteractionCodeAgentConfigSnapshot{
			AppID:          appID,
			Provider:       config.ProviderRef,
			Model:          config.Model,
			Runtime:        config.Runtime,
			CredentialType: config.CredentialType,
		}, nil
	}
	if session.Metadata.SpecTaskID != "" {
		loaded, err := s.Controller.Options.Store.GetSpecTask(ctx, session.Metadata.SpecTaskID)
		if err != nil {
			return nil, fmt.Errorf("failed to get spec task %s for ACP usage: %w", session.Metadata.SpecTaskID, err)
		}
		task = loaded
		if config := task.ActiveCodeAgentConfig(); config != nil {
			return &types.InteractionCodeAgentConfigSnapshot{
				Provider:       config.ProviderRef,
				Model:          config.Model,
				Runtime:        config.Runtime,
				CredentialType: config.CredentialType,
			}, nil
		}
		if task.HelixAppID != "" {
			appID = task.HelixAppID
		}
	}
	overrides := effectiveCodeAgentOverrides(session, task)
	if appID == "" {
		return nil, nil
	}

	app, err := s.Controller.Options.Store.GetApp(ctx, appID)
	if err != nil {
		return nil, fmt.Errorf("failed to get app %s for ACP usage: %w", appID, err)
	}
	effectiveApp := external_agent.ApplyCodeAgentOverrides(app, overrides)
	assistant := external_agent.FindZedExternalAssistant(effectiveApp)
	if assistant == nil {
		return nil, nil
	}
	provider, model := acpUsageProviderAndModel(assistant)
	return &types.InteractionCodeAgentConfigSnapshot{
		AppID:          appID,
		Provider:       provider,
		Model:          model,
		Runtime:        assistant.CodeAgentRuntime,
		CredentialType: assistant.CodeAgentCredentialType,
	}, nil
}

func (s *HelixAPIServer) snapshotLatestCodeAgentInteraction(ctx context.Context, session *types.Session) error {
	if session == nil || session.Metadata.AgentType != "zed_external" || len(session.Interactions) == 0 {
		return nil
	}
	interaction := session.Interactions[len(session.Interactions)-1]
	if interaction.CodeAgentConfigSnapshot != nil {
		return nil
	}
	snapshot, err := s.codeAgentConfigSnapshot(ctx, session)
	if err != nil {
		return err
	}
	interaction.CodeAgentConfigSnapshot = snapshot
	return nil
}

func acpUsageProviderAndModel(assistant *types.AssistantConfig) (string, string) {
	provider := assistant.Provider
	model := assistant.Model

	switch assistant.CodeAgentRuntime {
	case types.CodeAgentRuntimeClaudeCode:
		provider = "anthropic"
		if assistant.ClaudeSubscriptionModel != "" {
			model = assistant.ClaudeSubscriptionModel
		}
		if model == "" {
			model = "claude-subscription"
		}
	case types.CodeAgentRuntimeCodexCLI:
		provider = "openai"
		if model == "" {
			model = "codex-subscription"
		}
	case types.CodeAgentRuntimeAntigravityCLI:
		provider = "google"
		if model == "" {
			model = "antigravity-subscription"
		}
	default:
		if provider == "" {
			provider = strings.TrimSuffix(string(assistant.CodeAgentRuntime), "_cli")
		}
	}

	return provider, model
}
