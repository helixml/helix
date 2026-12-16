package server

// Shared code-agent execution configuration. SpecTasks and general sessions
// own complete execution configs. An org-agent session still keeps its parent
// App for identity and behavior, while this config selects the coding runtime.
// Both surfaces share the same Zed/ACP restart lifecycle.

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	external_agent "github.com/helixml/helix/api/pkg/external-agent"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
)

// effectiveCodeAgentOverrides picks legacy task overrides before startup
// migration and session overrides for App-backed chat sessions.
func effectiveCodeAgentOverrides(session *types.Session, task *types.SpecTask) *types.CodeAgentOverrides {
	if task != nil {
		return task.CodeAgentOverrides
	}
	if session == nil {
		return nil
	}
	return session.Metadata.CodeAgentOverrides
}

// resolveExecutionConfig describes the coding identity produced by an Agent
// plus a set of overrides. snapshotSessionID, when set, is used to reconstruct
// the identity of surfaces whose Agent has since been deleted, from the
// session's interaction snapshots.
func (s *HelixAPIServer) resolveExecutionConfig(
	ctx context.Context,
	appID string,
	overrides *types.CodeAgentOverrides,
	snapshotSessionID string,
) (*types.AgentExecutionConfig, error) {
	config := &types.AgentExecutionConfig{AgentID: appID, CodeAgentOverrides: overrides}

	if appID != "" {
		app, err := s.Store.GetApp(ctx, appID)
		switch {
		case err == nil:
			config.AgentAvailable = true
			config.AgentName = app.Config.Helix.Name
			effectiveApp := external_agent.ApplyCodeAgentOverrides(app, overrides)
			if assistant := external_agent.FindZedExternalAssistant(effectiveApp); assistant != nil {
				config.Runtime = assistant.CodeAgentRuntime
				if config.Runtime == "" {
					config.Runtime = types.CodeAgentRuntimeZedAgent
				}
				config.CredentialType = assistant.CodeAgentCredentialType
				config.ProviderRef, config.Model = acpUsageProviderAndModel(assistant)
				if assistant.CodeAgentRuntime != types.CodeAgentRuntimeClaudeCode &&
					assistant.CodeAgentRuntime != types.CodeAgentRuntimeCodexCLI &&
					assistant.CodeAgentRuntime != types.CodeAgentRuntimeAntigravityCLI {
					if assistant.GenerationModelProvider != "" {
						config.ProviderRef = assistant.GenerationModelProvider
					}
					if assistant.GenerationModel != "" {
						config.Model = assistant.GenerationModel
					}
				}
				config.ReasoningEffort = assistant.ReasoningEffort
			}
		case errors.Is(err, store.ErrNotFound):
			// Continue with interaction/session snapshots below.
		default:
			return nil, fmt.Errorf("failed to load agent: %w", err)
		}
	}

	if !config.AgentAvailable && snapshotSessionID != "" {
		interactions, _, err := s.Store.ListInteractions(ctx, &types.ListInteractionsQuery{
			SessionID: snapshotSessionID,
			Page:      0,
			PerPage:   20,
			Order:     "created DESC, id DESC",
		})
		if err != nil {
			return nil, fmt.Errorf("failed to load interactions: %w", err)
		}
		for _, interaction := range interactions {
			if interaction.CodeAgentConfigSnapshot == nil {
				continue
			}
			snapshot := interaction.CodeAgentConfigSnapshot
			config.Runtime = snapshot.Runtime
			config.CredentialType = snapshot.CredentialType
			config.ProviderRef = snapshot.Provider
			config.Model = snapshot.Model
			break
		}

		session, err := s.Store.GetSession(ctx, snapshotSessionID)
		switch {
		case err == nil:
			if config.Runtime == "" {
				config.Runtime = session.Metadata.CodeAgentRuntime
			}
			if config.AgentName == "" {
				config.AgentName = session.Metadata.ZedAgentName
			}
		case errors.Is(err, store.ErrNotFound):
		default:
			return nil, fmt.Errorf("failed to load session: %w", err)
		}
	}

	if config.Runtime == "" {
		config.Runtime = types.CodeAgentRuntimeZedAgent
	}
	if config.AgentName == "" {
		config.AgentName = string(config.Runtime)
	}
	if overrides != nil {
		if overrides.ProviderRef != "" {
			config.ProviderRef = overrides.ProviderRef
		}
		if overrides.Model != "" {
			config.Model = overrides.Model
		}
		if overrides.ReasoningEffort != "" {
			config.ReasoningEffort = overrides.ReasoningEffort
		}
		config.ServiceTier = overrides.ServiceTier
	}

	return config, nil
}

// validateCodeAgentOverrides rejects overrides that the Agent cannot honour —
// unsupported reasoning efforts, a service tier on a non-Codex runtime, a
// provider on a subscription agent, or a model the actor has no provider for.
func (s *HelixAPIServer) validateCodeAgentOverrides(
	ctx context.Context,
	appID string,
	overrides *types.CodeAgentOverrides,
	actorID string,
) error {
	if overrides == nil {
		return fmt.Errorf("code-agent overrides are required")
	}
	if overrides.ProviderRef != "" && overrides.Model == "" {
		return fmt.Errorf("model is required when provider_ref is set")
	}
	effort := strings.ToLower(strings.TrimSpace(overrides.ReasoningEffort))
	switch effort {
	case "", "none", "low", "medium", "high", "xhigh", "max", "ultra":
	default:
		return fmt.Errorf("unsupported reasoning effort %q", overrides.ReasoningEffort)
	}
	if overrides.ServiceTier != "" && overrides.ServiceTier != "fast" {
		return fmt.Errorf("unsupported service tier %q", overrides.ServiceTier)
	}
	app, err := s.Store.GetApp(ctx, appID)
	if err != nil {
		return fmt.Errorf("failed to load agent: %w", err)
	}
	effectiveApp := external_agent.ApplyCodeAgentOverrides(app, overrides)
	assistant := external_agent.FindZedExternalAssistant(effectiveApp)
	if assistant == nil {
		return fmt.Errorf("agent has no coding assistant")
	}
	if overrides.ServiceTier != "" && assistant.CodeAgentRuntime != types.CodeAgentRuntimeCodexCLI {
		return fmt.Errorf("service tier is only supported by Codex")
	}
	if assistant.CodeAgentCredentialType.IsSubscription() && overrides.ProviderRef != "" {
		return fmt.Errorf("subscription agents cannot override provider_ref")
	}
	snapshot, err := s.getProviderSnapshotForValidation(ctx, actorID, effectiveApp)
	if err != nil {
		return fmt.Errorf("failed to load providers: %w", err)
	}
	if reason := external_agent.ValidateAssistantModelConfig(effectiveApp, snapshot); reason != "" {
		return fmt.Errorf("%s", reason)
	}
	return nil
}

func (s *HelixAPIServer) validateCodeAgentExecutionConfig(
	ctx context.Context,
	config *types.CodeAgentExecutionConfig,
	actorID string,
	ownerID string,
	organizationID string,
) error {
	if config == nil {
		return fmt.Errorf("code_agent_config is required")
	}
	switch config.Runtime {
	case types.CodeAgentRuntimeZedAgent,
		types.CodeAgentRuntimeQwenCode,
		types.CodeAgentRuntimeClaudeCode,
		types.CodeAgentRuntimeGeminiCLI,
		types.CodeAgentRuntimeCodexCLI,
		types.CodeAgentRuntimeAntigravityCLI,
		types.CodeAgentRuntimeGooseCode,
		types.CodeAgentRuntimeOpenCode,
		types.CodeAgentRuntimeDeepSeekHarness:
	default:
		return fmt.Errorf("unsupported code-agent runtime %q", config.Runtime)
	}
	if config.Runtime == types.CodeAgentRuntimeAntigravityCLI && !config.CredentialType.IsSubscription() {
		return fmt.Errorf("antigravity_cli requires a Google account subscription")
	}
	if err := s.validateOrgCodeAgentHarness(ctx, organizationID, config.Runtime, config.CredentialType, config.ProviderRef); err != nil {
		return err
	}
	if config.CredentialType != types.CodeAgentCredentialTypeAPIKey &&
		config.CredentialType != types.CodeAgentCredentialTypeSubscription {
		return fmt.Errorf("unsupported credential type %q", config.CredentialType)
	}
	if config.CredentialType == types.CodeAgentCredentialTypeAPIKey &&
		(config.ProviderRef == "" || config.Model == "") {
		return fmt.Errorf("provider_ref and model are required for API-key code agents")
	}
	if config.CredentialType.IsSubscription() && config.ProviderRef != "" {
		return fmt.Errorf("subscription code agents cannot set provider_ref")
	}
	effort := strings.ToLower(strings.TrimSpace(config.ReasoningEffort))
	switch effort {
	case "", "none", "low", "medium", "high", "xhigh", "max", "ultra":
	default:
		return fmt.Errorf("unsupported reasoning effort %q", config.ReasoningEffort)
	}
	if config.ServiceTier != "" && config.ServiceTier != "fast" {
		return fmt.Errorf("unsupported service tier %q", config.ServiceTier)
	}
	if config.ServiceTier != "" && config.Runtime != types.CodeAgentRuntimeCodexCLI {
		return fmt.Errorf("service tier is only supported by Codex")
	}

	app := external_agent.AppFromCodeAgentConfig(config, ownerID, organizationID)
	snapshot, err := s.getProviderSnapshotForValidation(ctx, actorID, app)
	if err != nil {
		return fmt.Errorf("failed to load providers: %w", err)
	}
	if reason := external_agent.ValidateAssistantModelConfig(app, snapshot); reason != "" {
		return fmt.Errorf("%s", reason)
	}
	return nil
}

func orgDefaultCodeAgentConfig(config types.AssistantConfig) *types.CodeAgentExecutionConfig {
	return &types.CodeAgentExecutionConfig{
		Runtime:         config.CodeAgentRuntime,
		CredentialType:  config.CodeAgentCredentialType,
		ProviderRef:     config.Provider,
		Model:           config.Model,
		ReasoningEffort: config.ReasoningEffort,
	}
}

func (s *HelixAPIServer) newProjectCodeAgentConfig(
	ctx context.Context,
	organizationID string,
	explicit *types.CodeAgentExecutionConfig,
) (*types.CodeAgentExecutionConfig, error) {
	if explicit != nil || organizationID == "" || s.helixOrg == nil || s.helixOrg.configs == nil ||
		!s.helixOrg.configs.IsDefaultAgentConfigured(ctx, organizationID) {
		return explicit, nil
	}
	defaults, err := s.helixOrg.configs.GetDefaultAgentConfig(ctx, organizationID)
	if err != nil {
		return nil, fmt.Errorf("failed to load organization default runtime: %w", err)
	}
	return orgDefaultCodeAgentConfig(defaults), nil
}

// explainOrgDefaultRuntimeError says where to fix a project config that came
// from the organization's Default Runtime: the new-project dialog sends that
// default without showing its model, so the user cannot fix it there.
func (s *HelixAPIServer) explainOrgDefaultRuntimeError(ctx context.Context, organizationID string, config *types.CodeAgentExecutionConfig, err error) string {
	defaults, defaultsErr := s.newProjectCodeAgentConfig(ctx, organizationID, nil)
	if defaultsErr != nil || defaults == nil || config == nil ||
		defaults.Runtime != config.Runtime || defaults.ProviderRef != config.ProviderRef || defaults.Model != config.Model {
		return err.Error()
	}
	return fmt.Sprintf("The organization's Default Runtime can't be used: %s. An organization admin can change it in Settings > Default Runtime.", err)
}

func isDeferredNativeHarnessProjectConfig(config *types.CodeAgentExecutionConfig) bool {
	if config == nil || config.CredentialType != types.CodeAgentCredentialTypeAPIKey ||
		config.ProviderRef != "" || config.Model != "" {
		return false
	}
	return true
}

// Projects choose a harness, while each task chooses the credential source and
// model. Native harness projects therefore persist a runtime-only API default;
// the complete config is selected and validated when a task is created.
func (s *HelixAPIServer) validateProjectCodeAgentConfig(
	ctx context.Context,
	config *types.CodeAgentExecutionConfig,
	actorID string,
	ownerID string,
	organizationID string,
) error {
	if !isDeferredNativeHarnessProjectConfig(config) {
		return s.validateCodeAgentExecutionConfig(ctx, config, actorID, ownerID, organizationID)
	}
	return s.validateOrgCodeAgentHarness(
		ctx,
		organizationID,
		config.Runtime,
		config.CredentialType,
		"",
	)
}

func taskAgentExecutionConfig(config *types.CodeAgentExecutionConfig) *types.AgentExecutionConfig {
	if config == nil {
		return &types.AgentExecutionConfig{}
	}
	return &types.AgentExecutionConfig{
		AgentAvailable:  true,
		AgentName:       config.Runtime.ZedAgentName(),
		Runtime:         config.Runtime,
		CredentialType:  config.CredentialType,
		ProviderRef:     config.ProviderRef,
		Model:           config.Model,
		ReasoningEffort: config.ReasoningEffort,
		ServiceTier:     config.ServiceTier,
		CodeAgentConfig: config,
	}
}

func (s *HelixAPIServer) applySpecTaskExecutionConfig(
	ctx context.Context,
	user *types.User,
	task *types.SpecTask,
	session *types.Session,
	phase types.SpecTaskPhase,
	config *types.CodeAgentExecutionConfig,
	handoffReason string,
) (changed bool, restarted bool, httpErr *system.HTTPError) {
	actor, actorErr := requestTurnProvenance(ctx, user)
	if actorErr != nil {
		return false, false, system.NewHTTPError403(actorErr.Error())
	}
	if err := s.validateCodeAgentExecutionConfig(ctx, config, user.ID, task.UserID, task.OrganizationID); err != nil {
		return false, false, system.NewHTTPError400(err.Error())
	}
	if phase == "" {
		phase = types.SpecTaskPhaseForStatus(task.Status)
	}
	if phase != types.SpecTaskPhasePlanning && phase != types.SpecTaskPhaseImplementation {
		return false, false, system.NewHTTPError400("phase must be planning or implementation")
	}
	if reflect.DeepEqual(task.CodeAgentConfigForPhase(phase), config) &&
		task.HelixAppID == "" && task.CodeAgentOverrides == nil &&
		(session == nil || (session.ParentApp == "" && session.Metadata.CodeAgentOverrides == nil)) {
		return false, false, nil
	}
	activePhase := types.SpecTaskPhaseForStatus(task.Status)
	phaseIsActive := phase == activePhase
	live := phaseIsActive && session != nil && s.hasRunningAgentContainer(ctx, session.ID)
	if phaseIsActive && session != nil {
		var err error
		if live {
			err = s.cancelTurnsForSwitch(ctx, session.ID)
		} else {
			err = s.cancelOfflineTurnsForSwitch(ctx, session)
		}
		if err != nil {
			return false, false, system.NewHTTPError409(fmt.Sprintf("failed to stop the current agent turn before switching: %v", err))
		}
	}

	oldConfig := task.CodeAgentConfig
	if phase == types.SpecTaskPhasePlanning {
		oldConfig = task.PlanningCodeAgentConfig
	}
	oldAppID := task.HelixAppID
	oldOverrides := task.CodeAgentOverrides
	if phase == types.SpecTaskPhasePlanning {
		task.PlanningCodeAgentConfig = config
	} else {
		task.CodeAgentConfig = config
	}
	// A pre-start historical task may still keep its implementation agent in
	// the legacy App fields. Editing only its planner must not discard that
	// implementation source before start-time migration can materialize it.
	if phase == types.SpecTaskPhaseImplementation || task.CodeAgentConfig != nil {
		task.HelixAppID = ""
		task.CodeAgentOverrides = nil
	}
	if err := s.Store.UpdateSpecTask(ctx, task); err != nil {
		if phase == types.SpecTaskPhasePlanning {
			task.PlanningCodeAgentConfig = oldConfig
		} else {
			task.CodeAgentConfig = oldConfig
		}
		task.HelixAppID = oldAppID
		task.CodeAgentOverrides = oldOverrides
		return false, false, system.NewHTTPError500(fmt.Sprintf("failed to save code-agent config: %v", err))
	}
	rollback := func() {
		if phase == types.SpecTaskPhasePlanning {
			task.PlanningCodeAgentConfig = oldConfig
		} else {
			task.CodeAgentConfig = oldConfig
		}
		task.HelixAppID = oldAppID
		task.CodeAgentOverrides = oldOverrides
		if err := s.Store.UpdateSpecTask(ctx, task); err != nil {
			log.Error().Err(err).Str("task_id", task.ID).Msg("Failed to roll back task code-agent config")
		}
	}
	if !phaseIsActive || session == nil {
		return true, false, nil
	}
	if switchErr := s.switchAgentInPlaceForNextTurn(ctx, session, config.Runtime, "", agentSwitchOptions{
		actor:          actor,
		createHandoff:  live,
		handoffReason:  handoffReason,
		deliverLive:    live,
		clearParentApp: true,
	}); switchErr != nil {
		rollback()
		return false, false, switchErr
	}
	return true, live, nil
}

func (s *HelixAPIServer) applySessionCodeAgentExecutionConfig(
	ctx context.Context,
	user *types.User,
	session *types.Session,
	config *types.CodeAgentExecutionConfig,
	handoffReason string,
) (changed bool, restarted bool, httpErr *system.HTTPError) {
	actor, actorErr := requestTurnProvenance(ctx, user)
	if actorErr != nil {
		return false, false, system.NewHTTPError403(actorErr.Error())
	}
	if err := s.validateCodeAgentExecutionConfig(
		ctx, config, user.ID, session.Owner, session.OrganizationID,
	); err != nil {
		return false, false, system.NewHTTPError400(err.Error())
	}
	recoverPrompts := func(recoveryCtx context.Context) *system.HTTPError {
		resetCount, err := s.Store.ResetCrashedPromptsForSession(recoveryCtx, session.ID)
		if err != nil {
			return system.NewHTTPError500(fmt.Sprintf("failed to reset crashed prompts after saving code-agent config: %v", err))
		}
		shouldNudge := resetCount > 0
		var recoveryErr error
		recoveredProviderPrompt, err := s.recoverProviderFailedActivationAfterConfigChange(recoveryCtx, session)
		shouldNudge = shouldNudge || recoveredProviderPrompt
		if err != nil {
			recoveryErr = errors.Join(recoveryErr, fmt.Errorf("recover provider-failed prompt: %w", err))
		}
		recoveredStartupPrompt, err := s.recoverStoppedStartupPromptAfterConfigChange(recoveryCtx, session)
		shouldNudge = shouldNudge || recoveredStartupPrompt
		if err != nil {
			recoveryErr = errors.Join(recoveryErr, fmt.Errorf("recover startup-failed prompt: %w", err))
		}
		if shouldNudge {
			go func() {
				nudgeCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				s.processAnyPendingPrompt(nudgeCtx, session.ID)
			}()
		}
		if recoveryErr != nil {
			return system.NewHTTPError500(fmt.Sprintf("failed to recover prompts after saving code-agent config: %v", recoveryErr))
		}
		return nil
	}
	sameConfig := reflect.DeepEqual(session.Metadata.CodeAgentConfig, config) &&
		session.Metadata.CodeAgentOverrides == nil &&
		sessionUsesAgentRuntime(session, config.Runtime)

	startupRecovery, err := s.failedOrgBotStartupTurn(ctx, session)
	if err != nil {
		return false, false, system.NewHTTPError500(err.Error())
	}
	if sameConfig && startupRecovery == nil {
		return false, false, recoverPrompts(ctx)
	}

	live := s.hasRunningAgentContainer(ctx, session.ID)
	var unlockPromptDrain func()
	var recoveryCancel context.CancelFunc
	defer func() {
		if unlockPromptDrain != nil {
			unlockPromptDrain()
		}
		if recoveryCancel != nil {
			recoveryCancel()
		}
	}()
	if startupRecovery != nil {
		unlockPromptDrain = s.lockPromptDrain(session.ID)
		// StopDesktop intentionally outlives the HTTP request. Hydra has its own
		// five-minute teardown budget, and the session/config writes must finish
		// against the same bounded context after the container is confirmed gone.
		ctx, recoveryCancel = context.WithTimeout(context.WithoutCancel(ctx), 6*time.Minute)
		startupRecovery, err = s.stopFailedOrgBotStartup(ctx, session)
		if err == nil && startupRecovery != nil {
			live = false
		}
	}
	if err == nil && startupRecovery == nil {
		if unlockPromptDrain != nil {
			current, reloadErr := s.Store.GetSession(ctx, session.ID)
			if reloadErr != nil {
				err = fmt.Errorf("reload session after failed startup recovery changed: %w", reloadErr)
			} else {
				*session = *current
				if reflect.DeepEqual(session.Metadata.CodeAgentConfig, config) &&
					session.Metadata.CodeAgentOverrides == nil &&
					sessionUsesAgentRuntime(session, config.Runtime) {
					return false, false, recoverPrompts(ctx)
				}
			}
			live = s.hasRunningAgentContainer(ctx, session.ID)
		}
		if err == nil && live {
			err = s.cancelTurnsForSwitch(ctx, session.ID)
		} else if err == nil {
			err = s.cancelOfflineTurnsForSwitch(ctx, session)
		}
	}
	if err != nil {
		return false, false, system.NewHTTPError409(
			fmt.Sprintf("failed to stop the current agent turn before switching: %v", err))
	}

	oldConfig := session.Metadata.CodeAgentConfig
	oldOverrides := session.Metadata.CodeAgentOverrides
	recoverStartupPromptAfterFailure := func(recoveryCtx context.Context) {
		if startupRecovery == nil {
			return
		}
		if _, recoveryErr := s.Store.RecoverFailedPrompt(
			recoveryCtx, session.ID, startupRecovery.PromptID, startupRecovery.ID,
		); recoveryErr != nil {
			log.Error().Err(recoveryErr).
				Str("session_id", session.ID).
				Str("prompt_id", startupRecovery.PromptID).
				Msg("Failed to recover startup prompt after code-agent config change failed")
		}
	}
	session.Metadata.CodeAgentConfig = config
	session.Metadata.CodeAgentOverrides = nil
	if _, err := s.Store.UpdateSession(ctx, *session); err != nil {
		session.Metadata.CodeAgentConfig = oldConfig
		session.Metadata.CodeAgentOverrides = oldOverrides
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		recoverStartupPromptAfterFailure(cleanupCtx)
		cancel()
		return false, false, system.NewHTTPError500(fmt.Sprintf("failed to save code-agent config: %v", err))
	}
	rollback := func(rollbackCtx context.Context) {
		session.Metadata.CodeAgentConfig = oldConfig
		session.Metadata.CodeAgentOverrides = oldOverrides
		if _, err := s.Store.UpdateSession(rollbackCtx, *session); err != nil {
			log.Error().Err(err).Str("session_id", session.ID).Msg("Failed to roll back session code-agent config")
		}
	}

	if switchErr := s.switchAgentInPlaceForNextTurn(
		ctx, session, config.Runtime, session.ParentApp, agentSwitchOptions{
			actor:         actor,
			createHandoff: live,
			handoffReason: handoffReason,
			deliverLive:   live,
		},
	); switchErr != nil {
		if startupRecovery != nil {
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			rollback(cleanupCtx)
			recoverStartupPromptAfterFailure(cleanupCtx)
			cancel()
		} else {
			rollback(ctx)
		}
		return false, false, switchErr
	}
	if resetErr := recoverPrompts(ctx); resetErr != nil {
		return true, live, resetErr
	}
	return true, live, nil
}

func (s *HelixAPIServer) stopFailedOrgBotStartup(ctx context.Context, session *types.Session) (*types.Interaction, error) {
	recovery, err := s.failedOrgBotStartupTurn(ctx, session)
	if err != nil || recovery == nil {
		return recovery, err
	}
	if s.isExternalAgentConnected(session.ID) {
		return nil, nil
	}
	if s.externalAgentExecutor == nil {
		return nil, errors.New("external agent executor is not configured")
	}
	// HasRunningContainer can be false when executor tracking is stale. Hydra's
	// idempotent stop confirms absence on the owning sandbox in either case.
	if err := s.externalAgentExecutor.StopDesktop(ctx, session.ID); err != nil {
		return nil, err
	}
	if s.hasRunningAgentContainer(ctx, session.ID) {
		return nil, errors.New("failed startup desktop is still running after stop")
	}
	current, err := s.Store.GetSession(ctx, session.ID)
	if err != nil {
		return nil, fmt.Errorf("reload session after stopping failed startup desktop: %w", err)
	}
	*session = *current
	settled, err := s.Store.MarkStaleInteractionErrorIfWaiting(
		ctx, recovery.ID, recovery.GenerationID, recovery.Updated, externalAgentStoppedTurnError,
	)
	if err != nil {
		return nil, fmt.Errorf("settle failed startup turn %s: %w", recovery.ID, err)
	}
	if !settled {
		return nil, errors.New("failed startup turn changed while its desktop was stopping")
	}
	return recovery, nil
}

func (s *HelixAPIServer) failedOrgBotStartupTurn(ctx context.Context, session *types.Session) (*types.Interaction, error) {
	if session == nil || session.Metadata.OrgWorkerID == "" || s.isExternalAgentConnected(session.ID) {
		return nil, nil
	}
	interactions, _, err := s.Store.ListInteractions(ctx, &types.ListInteractionsQuery{
		SessionID:    session.ID,
		GenerationID: session.GenerationID,
		PerPage:      2,
		Order:        "created DESC, id DESC",
	})
	if err != nil {
		return nil, fmt.Errorf("load recent interactions for failed startup recovery: %w", err)
	}
	if len(interactions) != 2 {
		return nil, nil
	}
	waiting, failed := interactions[0], interactions[1]
	if waiting == nil || failed == nil ||
		waiting.State != types.InteractionStateWaiting ||
		failed.State != types.InteractionStateError ||
		waiting.PromptID == "" || waiting.PromptID != failed.PromptID ||
		!strings.HasPrefix(failed.Error, "Agent startup failed: failed to fetch config: status 422:") {
		return nil, nil
	}
	entry, err := s.Store.GetLatestActivationPromptHistoryEntry(ctx, session.ID)
	if err != nil {
		return nil, fmt.Errorf("load latest activation prompt for failed startup recovery: %w", err)
	}
	if entry == nil || entry.DeletedAt != nil || entry.ID != waiting.PromptID ||
		(entry.Status != "sent" && entry.Status != "sending") {
		return nil, nil
	}
	waitingInteractions, waitingCount, err := s.Store.ListInteractions(ctx, &types.ListInteractionsQuery{
		SessionID:    session.ID,
		GenerationID: session.GenerationID,
		State:        types.InteractionStateWaiting,
		PerPage:      2,
		Order:        "created DESC, id DESC",
	})
	if err != nil {
		return nil, fmt.Errorf("count waiting interactions for failed startup recovery: %w", err)
	}
	if waitingCount != 1 || len(waitingInteractions) != 1 || waitingInteractions[0].ID != waiting.ID {
		return nil, nil
	}
	return waiting, nil
}

func (s *HelixAPIServer) recoverStoppedStartupPromptAfterConfigChange(ctx context.Context, session *types.Session) (bool, error) {
	if session == nil || session.Metadata.OrgWorkerID == "" {
		return false, nil
	}
	entry, err := s.Store.GetLatestActivationPromptHistoryEntry(ctx, session.ID)
	if err != nil || entry == nil || entry.DeletedAt != nil {
		return false, err
	}
	interactions, _, err := s.Store.ListInteractions(ctx, &types.ListInteractionsQuery{
		SessionID:    session.ID,
		PromptID:     entry.ID,
		GenerationID: session.GenerationID,
		PerPage:      2,
		Order:        "created DESC, id DESC",
	})
	if err != nil {
		return false, err
	}
	if len(interactions) != 2 || interactions[0].State != types.InteractionStateError ||
		interactions[0].Error != externalAgentStoppedTurnError ||
		interactions[1].State != types.InteractionStateError ||
		!strings.HasPrefix(interactions[1].Error, "Agent startup failed: failed to fetch config: status 422:") {
		return false, nil
	}
	return s.Store.RecoverFailedPrompt(ctx, session.ID, entry.ID, interactions[0].ID)
}

// cancelTurnsForSwitch drains every in-flight turn so the agent is idle before
// its configuration is swapped underneath it.
func (s *HelixAPIServer) cancelTurnsForSwitch(ctx context.Context, sessionID string) error {
	const maxTurns = 100
	for i := 0; i < maxTurns; i++ {
		status, err := s.cancelActiveTurn(ctx, sessionID)
		if err != nil {
			return err
		}
		if status == "noop" {
			return nil
		}
		if status == "pending" {
			return fmt.Errorf("external agent cancellation is pending acknowledgement")
		}
	}
	return fmt.Errorf("more than %d active turns remain", maxTurns)
}

func (s *HelixAPIServer) hasRunningAgentContainer(ctx context.Context, sessionID string) bool {
	return s.externalAgentExecutor != nil && s.externalAgentExecutor.HasRunningContainer(ctx, sessionID)
}

// cancelOfflineTurnsForSwitch clears queued rows without contacting an agent.
// HasRunningContainer is authoritative: when it is false, no sandbox process
// can acknowledge a cancellation and leaving a Waiting row would make the UI
// look active indefinitely.
func (s *HelixAPIServer) cancelOfflineTurnsForSwitch(ctx context.Context, session *types.Session) error {
	interactions, _, err := s.Store.ListInteractions(ctx, &types.ListInteractionsQuery{
		SessionID:    session.ID,
		GenerationID: session.GenerationID,
		PerPage:      10_000,
	})
	if err != nil {
		return fmt.Errorf("list queued interactions: %w", err)
	}
	for _, interaction := range interactions {
		if interaction == nil || interaction.State != types.InteractionStateWaiting {
			continue
		}
		if _, err := s.interruptWaitingInteraction(ctx, session, interaction); err != nil {
			return err
		}
	}
	return nil
}

func (s *HelixAPIServer) codeAgentRuntimeForApp(ctx context.Context, appID string) (types.CodeAgentRuntime, error) {
	app, err := s.Store.GetApp(ctx, appID)
	if err != nil {
		return "", fmt.Errorf("failed to load agent: %w", err)
	}
	assistant := external_agent.FindZedExternalAssistant(app)
	if assistant == nil {
		return "", fmt.Errorf("agent has no coding assistant")
	}
	if assistant.CodeAgentRuntime == "" {
		return types.CodeAgentRuntimeZedAgent, nil
	}
	return assistant.CodeAgentRuntime, nil
}

// codeAgentConfigTarget describes an App-backed chat surface whose coding
// identity is being changed.
type codeAgentConfigTarget struct {
	// surface names the caller in user-facing errors ("spec tasks", "sessions").
	surface string
	// requiredAgentKind, when set, restricts which Agents this surface may
	// switch to. Org chart chat accepts any Agent with a coding assistant.
	requiredAgentKind string
	// session runs the agent. Nil when the surface has not started one yet, in
	// which case the new configuration simply applies on first start.
	session *types.Session
	// agentID and overrides are the currently persisted identity, used for the
	// no-op check and for rolling back a failed switch.
	agentID   string
	overrides *types.CodeAgentOverrides
	// persist writes the new App-backed identity to its owning session row.
	persist func(ctx context.Context, agentID string, overrides *types.CodeAgentOverrides) error
	// handoffReason is shown to the freshly started agent thread.
	handoffReason string
}

// persistSessionCodeAgentConfig writes a coding identity onto a session row.
// The agent id is ignored on purpose: switchAgentInPlaceForNextTurn repoints
// ParentApp itself, and it owns that binding.
func (s *HelixAPIServer) persistSessionCodeAgentConfig(
	session *types.Session,
) func(context.Context, string, *types.CodeAgentOverrides) error {
	return func(ctx context.Context, _ string, overrides *types.CodeAgentOverrides) error {
		session.Metadata.CodeAgentOverrides = overrides
		_, err := s.Store.UpdateSession(ctx, *session)
		return err
	}
}

// applyCodeAgentExecutionConfig validates the requested identity, persists it,
// and — when a session is live — cancels the in-flight turn and starts a fresh
// ACP thread seeded with the prior transcript. Returns whether anything changed
// and whether a new agent thread was started. Persistence is rolled back if the
// switch fails, so the stored identity always matches the running agent.
func (s *HelixAPIServer) applyCodeAgentExecutionConfig(
	ctx context.Context,
	user *types.User,
	target codeAgentConfigTarget,
	req types.SessionExecutionConfigUpdateRequest,
) (changed bool, restarted bool, httpErr *system.HTTPError) {
	actor, actorErr := requestTurnProvenance(ctx, user)
	if actorErr != nil {
		return false, false, system.NewHTTPError403(actorErr.Error())
	}
	targetAgentID := target.agentID
	// Only a genuine change of Agent is re-checked: re-sending the surface's
	// current agent id alongside a model edit is not an agent switch, and must
	// not be held to the switch-target rules.
	if req.AgentID != "" && req.AgentID != target.agentID {
		targetAgentID = req.AgentID
		targetApp, appErr := s.Store.GetApp(ctx, targetAgentID)
		if appErr != nil {
			return false, false, system.NewHTTPError400("selected agent not found")
		}
		if authErr := s.authorizeUserToApp(ctx, user, targetApp, types.ActionGet); authErr != nil {
			return false, false, system.NewHTTPError403(authErr.Error())
		}
		if target.requiredAgentKind != "" {
			if kindErr := requireAgentKind(targetApp, target.requiredAgentKind, target.surface); kindErr != nil {
				return false, false, system.NewHTTPError400(kindErr.Error())
			}
		}
	}
	if err := s.validateCodeAgentOverrides(ctx, targetAgentID, req.CodeAgentOverrides, user.ID); err != nil {
		return false, false, system.NewHTTPError400(err.Error())
	}
	if targetAgentID == target.agentID && reflect.DeepEqual(target.overrides, req.CodeAgentOverrides) {
		return false, false, nil
	}

	live := target.session != nil && s.hasRunningAgentContainer(ctx, target.session.ID)
	if target.session != nil {
		var cancelErr error
		if live {
			cancelErr = s.cancelTurnsForSwitch(ctx, target.session.ID)
		} else {
			cancelErr = s.cancelOfflineTurnsForSwitch(ctx, target.session)
		}
		if cancelErr != nil {
			return false, false, system.NewHTTPError409(
				fmt.Sprintf("failed to stop the current agent turn before switching: %v", cancelErr))
		}
	}

	if err := target.persist(ctx, targetAgentID, req.CodeAgentOverrides); err != nil {
		return false, false, system.NewHTTPError500(fmt.Sprintf("failed to save code-agent overrides: %v", err))
	}
	rollback := func() {
		if err := target.persist(ctx, target.agentID, target.overrides); err != nil {
			log.Error().Err(err).
				Str("surface", target.surface).
				Str("agent_id", target.agentID).
				Msg("Failed to roll back code-agent overrides after a failed switch")
		}
	}

	if target.session == nil {
		return true, false, nil
	}

	runtime, err := s.codeAgentRuntimeForApp(ctx, targetAgentID)
	if err != nil {
		rollback()
		return false, false, system.NewHTTPError400(err.Error())
	}
	if switchErr := s.switchAgentInPlaceForNextTurn(
		ctx, target.session, runtime, targetAgentID, agentSwitchOptions{
			actor:         actor,
			createHandoff: live,
			handoffReason: target.handoffReason,
			deliverLive:   live,
		},
	); switchErr != nil {
		rollback()
		return false, false, switchErr
	}
	return true, live, nil
}
