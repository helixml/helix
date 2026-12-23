package server

// Fork-and-pause endpoint. Designed in helix-specs:002081_kickoff-mid-session
// and validated end-to-end against a live stack in
// helix-specs:002082_what-i-want-to-do-is (2026-06-09, 17/17 backend
// assertions + 7/9 UI walkthrough scenarios — see that task's design.md for
// the outcome report and screenshots).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/data"
	external_agent "github.com/helixml/helix/api/pkg/external-agent"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
)

// ForkSessionRequest is the body of POST /api/v1/sessions/{id}/fork.
// Exactly one of HelixAppID / CodeAgentRuntime must drive the target choice.
// In practice the frontend chat-panel dropdown sends HelixAppID (the app the
// user picked); CodeAgentRuntime is a power-user / scripted-caller shortcut.
type ForkSessionRequest struct {
	HelixAppID       string                 `json:"helix_app_id,omitempty"`
	CodeAgentRuntime types.CodeAgentRuntime `json:"code_agent_runtime,omitempty"`

	// AutoCommitUncommitted, when true, runs `git add -A && git commit
	// && git push` per dirty repo in the parent's container BEFORE the
	// parent is paused. Without this, any uncommitted file edits or
	// unpushed commits in the parent's container would be invisible to
	// the child (which boots a fresh clone). Defaults to true at the
	// API level — pass false explicitly to opt out (loses changes).
	// Push failures abort the fork; the parent is NOT paused.
	AutoCommitUncommitted *bool `json:"auto_commit_uncommitted,omitempty"`
}

// ForkSessionResponse identifies the child session created by the fork.
// The frontend uses NewSessionID to navigate the chat panel.
type ForkSessionResponse struct {
	NewSessionID string `json:"new_session_id"`
}

// forkSession godoc
// @Summary Fork a session to a different agent (fork-and-pause)
// @Description Creates a new session with the target agent, seeded with the parent's transcript, and pauses the parent. The parent remains as a frozen checkpoint.
// @Tags    sessions
// @Accept  json
// @Produce json
// @Param   id path string true "Source session ID to fork from"
// @Param   request body ForkSessionRequest true "Target runtime selection"
// @Success 200 {object} ForkSessionResponse
// @Router  /api/v1/sessions/{id}/fork [post]
// @Security BearerAuth
func (apiServer *HelixAPIServer) forkSession(_ http.ResponseWriter, req *http.Request) (*ForkSessionResponse, *system.HTTPError) {
	sourceID := mux.Vars(req)["id"]
	if sourceID == "" {
		return nil, system.NewHTTPError400("cannot fork session without id")
	}

	ctx := req.Context()
	user := getRequestUser(req)
	if user == nil {
		return nil, system.NewHTTPError401("unauthenticated")
	}

	var body ForkSessionRequest
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		// Empty body is fine — the user may want to fork to the same app with
		// no runtime override (rejected below by the same-runtime check, which
		// is the right error message in that case).
		if !errors.Is(err, io.EOF) {
			return nil, system.NewHTTPError400(fmt.Sprintf("invalid request body: %v", err))
		}
	}

	parent, err := apiServer.Store.GetSession(ctx, sourceID)
	if err != nil {
		return nil, system.NewHTTPError404(fmt.Sprintf("source session %s not found", sourceID))
	}

	if err := apiServer.authorizeUserToSession(ctx, user, parent, types.ActionUpdate); err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}
	if parent.Metadata.AgentType != "zed_external" {
		return nil, system.NewHTTPError400(
			fmt.Sprintf("source session is not an external agent session (agent_type=%q)", parent.Metadata.AgentType))
	}
	if parent.Metadata.Paused {
		return nil, system.NewHTTPError409(
			fmt.Sprintf("source session is paused (reason: %s); fork from its active descendant instead", parent.Metadata.PausedReason))
	}

	target, httpErr := apiServer.resolveForkTarget(ctx, user, parent, body)
	if httpErr != nil {
		return nil, httpErr
	}
	targetRuntime := target.Runtime
	targetAppID := target.AppID
	if err := apiServer.validateOrgCodeAgentHarness(ctx, parent.OrganizationID, target.Runtime, target.CredentialType, target.ProviderRef); err != nil {
		return nil, system.NewHTTPError422(err.Error())
	}
	// Reject the fork only when NOTHING about how the child runs would
	// change: same app (or no app override, falling back to the parent's)
	// AND same runtime. Two apps that share a runtime can still differ in
	// model / credentials / system prompt — e.g. claude_code on Opus vs
	// claude_code on Sonnet — so an app change alone is enough to justify
	// the fork.
	sameApp := targetAppID == "" || targetAppID == parent.ParentApp
	sameRuntime := targetRuntime == parent.Metadata.CodeAgentRuntime
	if sameApp && sameRuntime {
		return nil, system.NewHTTPError400(
			fmt.Sprintf("source session is already using %s in this app; pick a different agent or runtime", targetRuntime))
	}
	if parent.Metadata.SpecTaskID != "" {
		task, err := apiServer.Store.GetSpecTask(ctx, parent.Metadata.SpecTaskID)
		if err != nil {
			return nil, system.NewHTTPError500(fmt.Sprintf("failed to load task for fork: %v", err))
		}
		if task == nil {
			return nil, system.NewHTTPError500("failed to load task for fork: task not found")
		}
		if err := apiServer.authorizeSpecTaskExecutionAs(ctx, task, parent.Owner); err != nil {
			return nil, system.NewHTTPError403(fmt.Sprintf("task runtime owner cannot fork this session: %v", err))
		}
	}

	// Pre-fork checkpoint: commit & push any uncommitted edits in the
	// parent's container so the child (which clones fresh) sees the
	// in-progress work. Default is on; explicit false opts out.
	// Failure here aborts the fork — better to surface a git error to
	// the user than to silently abandon their changes.
	if body.AutoCommitUncommitted == nil || *body.AutoCommitUncommitted {
		// Conventional-commit format because the helix repo's commit-msg
		// hook rejects anything else. `chore(fork): …` keeps the
		// auto-generated checkpoint distinguishable from real work.
		commitMsg := fmt.Sprintf("chore(fork): pre-fork checkpoint before switching to %s", string(targetRuntime))

		// Resolve the spec task's branch so the desktop can recover
		// if the parent's container is still on `main` (which it will
		// be if the agent hasn't run `git checkout <feature-branch>`
		// yet — see commitAndPushUncommittedRepos doc for why). Uses
		// resolveExpectedBranch so we fall back to the generated
		// default when BranchName hasn't been materialised yet (tasks
		// in planning / spec_review).
		expectedBranch := ""
		if parent.Metadata.SpecTaskID != "" {
			if specTask, err := apiServer.Store.GetSpecTask(ctx, parent.Metadata.SpecTaskID); err == nil && specTask != nil {
				expectedBranch = resolveExpectedBranch(specTask)
			}
		}

		if pushErr := apiServer.commitAndPushUncommittedRepos(ctx, parent.ID, commitMsg, expectedBranch); pushErr != nil {
			return nil, system.NewHTTPError409(
				fmt.Sprintf("pre-fork commit+push failed; fork aborted, parent is still live. Fix git state and retry: %v", pushErr))
		}
	}

	child, forkErr := apiServer.forkSessionFromParent(ctx, user, parent, targetRuntime, targetAppID)
	if forkErr != nil {
		return nil, forkErr
	}

	return &ForkSessionResponse{NewSessionID: child.ID}, nil
}

type forkTarget struct {
	Runtime        types.CodeAgentRuntime
	AppID          string
	CredentialType types.CodeAgentCredentialType
	ProviderRef    string
}

// resolveForkTarget chooses the runtime, app, and credential source the child
// or switched session will adopt. Precedence:
//   - explicit body.CodeAgentRuntime wins (power-user shortcut)
//   - body.HelixAppID is resolved to the app's zed_external assistant runtime
//   - if neither is supplied, fall back to the parent's app (will hit the
//     "already using <runtime>" 400 above — the user must change something)
//
// When HelixAppID is set we return it as AppID so the child can carry
// its own ParentApp linkage; otherwise we reuse the parent's ParentApp.
func (apiServer *HelixAPIServer) resolveForkTarget(
	ctx context.Context,
	user *types.User,
	parent *types.Session,
	body ForkSessionRequest,
) (forkTarget, *system.HTTPError) {
	if parent.Metadata.SpecTaskID != "" {
		if body.HelixAppID != "" || body.CodeAgentRuntime != "" {
			return forkTarget{}, system.NewHTTPError400("SpecTask forks inherit code_agent_config; App and runtime overrides are not supported")
		}
		task, err := apiServer.Store.GetSpecTask(ctx, parent.Metadata.SpecTaskID)
		if err != nil {
			return forkTarget{}, system.NewHTTPError400(fmt.Sprintf("failed to load SpecTask execution config: %v", err))
		}
		config := task.ActiveCodeAgentConfig()
		if config == nil {
			return forkTarget{}, system.NewHTTPError400("SpecTask has no code_agent_config")
		}
		return forkTarget{
			Runtime:        config.Runtime,
			CredentialType: config.CredentialType,
			ProviderRef:    config.ProviderRef,
		}, nil
	}
	appID := body.HelixAppID
	if appID == "" {
		appID = parent.ParentApp
	}
	if appID == "" {
		return forkTarget{}, system.NewHTTPError400("target app cannot be resolved: no helix_app_id provided and parent has no ParentApp")
	}

	app, err := apiServer.Store.GetApp(ctx, appID)
	if err != nil {
		return forkTarget{}, system.NewHTTPError404(fmt.Sprintf("failed to look up target app %s: %v", appID, err))
	}
	if err := apiServer.authorizeUserToApp(ctx, user, app, types.ActionGet); err != nil {
		return forkTarget{}, system.NewHTTPError403("access denied")
	}
	if parent.OrganizationID != "" && app.OrganizationID != "" && app.OrganizationID != parent.OrganizationID {
		return forkTarget{}, system.NewHTTPError403("access denied")
	}
	expectedKind := types.AgentKindCoding
	if parent.ParentApp != "" {
		currentApp, currentErr := apiServer.Store.GetApp(ctx, parent.ParentApp)
		if currentErr == nil && currentApp.AgentKind == types.AgentKindOrg {
			expectedKind = types.AgentKindOrg
		}
	}
	if err := requireAgentKind(app, expectedKind, "agent switching"); err != nil {
		return forkTarget{}, system.NewHTTPError400(err.Error())
	}
	var zedAssistant *types.AssistantConfig
	for i := range app.Config.Helix.Assistants {
		if app.Config.Helix.Assistants[i].AgentType == types.AgentTypeZedExternal {
			zedAssistant = &app.Config.Helix.Assistants[i]
			break
		}
	}
	if body.CodeAgentRuntime != "" {
		target := forkTarget{
			Runtime: body.CodeAgentRuntime,
			AppID:   appID,
		}
		if !body.CodeAgentRuntime.SupportsAPIProviders() {
			target.CredentialType = types.CodeAgentCredentialTypeSubscription
		} else if zedAssistant != nil && zedAssistant.CodeAgentRuntime == body.CodeAgentRuntime {
			target.CredentialType = zedAssistant.CodeAgentCredentialType
			if !target.CredentialType.IsSubscription() {
				target.ProviderRef, _ = external_agent.AssistantModelSelection(zedAssistant)
			}
		}
		return target, nil
	}
	if zedAssistant == nil {
		return forkTarget{}, system.NewHTTPError400(fmt.Sprintf("target app %s has no zed_external assistant", appID))
	}
	runtime := zedAssistant.CodeAgentRuntime
	if runtime == "" {
		runtime = types.CodeAgentRuntimeZedAgent
	}
	credType := zedAssistant.CodeAgentCredentialType
	if !runtime.SupportsAPIProviders() && credType == "" {
		credType = types.CodeAgentCredentialTypeSubscription
	}
	providerRef := ""
	if !credType.IsSubscription() {
		providerRef, _ = external_agent.AssistantModelSelection(zedAssistant)
	}
	return forkTarget{
		Runtime:        runtime,
		AppID:          appID,
		CredentialType: credType,
		ProviderRef:    providerRef,
	}, nil
}

// forkSessionFromParent does the actual fork: snapshot parent's transcript,
// create the child session row + fork_seed interaction, mark parent paused,
// provision the desktop container for the child. Mutations happen in this
// order so a desktop-provisioning failure leaves the DB consistent (child
// exists with its seed, parent is paused) — re-fork is unnecessary; the
// child can just be started again via the normal resume path.
func (apiServer *HelixAPIServer) forkSessionFromParent(
	ctx context.Context,
	user *types.User,
	parent *types.Session,
	targetRuntime types.CodeAgentRuntime,
	targetAppID string,
) (*types.Session, *system.HTTPError) {
	forker, err := requestTurnProvenance(ctx, user)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}
	parentInteractions, _, err := apiServer.Store.ListInteractions(ctx, &types.ListInteractionsQuery{
		SessionID:    parent.ID,
		GenerationID: parent.GenerationID,
		PerPage:      10_000,
	})
	if err != nil {
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to load parent interactions: %v", err))
	}

	transcript := serializeTranscript(parentInteractions, maxTranscriptBytes)
	completedCount := 0
	var lastCompletedID string
	for _, in := range parentInteractions {
		if in == nil || in.Trigger == types.InteractionTriggerForkSeed {
			continue
		}
		if in.State == types.InteractionStateComplete {
			completedCount++
			lastCompletedID = in.ID
		}
	}

	now := time.Now()
	parentAppID := parent.ParentApp
	childAppID := targetAppID
	if childAppID == "" {
		childAppID = parentAppID
	}

	child := &types.Session{
		ID:             system.GenerateSessionID(),
		Name:           parent.Name,
		Created:        now,
		Updated:        now,
		Mode:           parent.Mode,
		Type:           parent.Type,
		Provider:       parent.Provider,
		ModelName:      parent.ModelName,
		Owner:          parent.Owner,
		OwnerType:      parent.OwnerType,
		OrganizationID: parent.OrganizationID,
		ProjectID:      parent.ProjectID,
		ParentApp:      childAppID,
		// LoraDir survives — if the parent was running a fine-tuned
		// model, the child needs the same weights pointer or it'll
		// silently fall back to the base model.
		LoraDir: parent.LoraDir,
		Metadata: types.SessionMetadata{
			// Conversation + agent setup the user configured on the parent.
			Stream:              parent.Metadata.Stream,
			SystemPrompt:        parent.Metadata.SystemPrompt,
			AssistantID:         parent.Metadata.AssistantID,
			HelixVersion:        data.GetHelixVersion(),
			AgentType:           "zed_external",
			ExternalAgentConfig: parent.Metadata.ExternalAgentConfig,
			SpecTaskID:          parent.Metadata.SpecTaskID,
			ProjectID:           parent.Metadata.ProjectID,
			WorkSessionID:       parent.Metadata.WorkSessionID,
			SessionRole:         parent.Metadata.SessionRole,
			CallbackURL:         parent.Metadata.CallbackURL,

			// Tooling, RAG, fine-tune knobs the user explicitly turned on.
			// Without these the child silently loses capabilities the user
			// had configured (e.g. attached documents, enabled tools).
			ActiveTools:         append([]string(nil), parent.Metadata.ActiveTools...),
			RagEnabled:          parent.Metadata.RagEnabled,
			RagSettings:         parent.Metadata.RagSettings,
			TextFinetuneEnabled: parent.Metadata.TextFinetuneEnabled,
			UploadedDataID:      parent.Metadata.UploadedDataID,
			DocumentIDs:         parent.Metadata.DocumentIDs,
			SessionRAGResults:   parent.Metadata.SessionRAGResults,
			DocumentGroupID:     parent.Metadata.DocumentGroupID,

			// App-level customisation + display settings + lifecycle.
			AppQueryParams:          parent.Metadata.AppQueryParams,
			Priority:                parent.Metadata.Priority,
			AgentVideoWidth:         parent.Metadata.AgentVideoWidth,
			AgentVideoHeight:        parent.Metadata.AgentVideoHeight,
			AgentVideoRefreshRate:   parent.Metadata.AgentVideoRefreshRate,
			ImplementationTaskIndex: parent.Metadata.ImplementationTaskIndex,
			Phase:                   parent.Metadata.Phase,
			TitleHistory:            parent.Metadata.TitleHistory,

			// Target runtime/agent — overrides parent's.
			CodeAgentRuntime: targetRuntime,
			ZedAgentName:     targetRuntime.ZedAgentName(),
			// Fork lineage.
			ParentSessionID:       parent.ID,
			ForkedAt:              now,
			ForkedAtInteractionID: lastCompletedID,

			// Intentionally NOT copied (child needs fresh state, not parent's):
			//   ZedThreadID, DevContainerID, ContainerName/ID/IP, SandboxID,
			//   SwayVersion, GPUVendor, RenderNode, StatusMessage,
			//   ExternalAgentID, ExternalAgentStatus, PausedScreenshotPath,
			//   Paused*, Eval*, GenerationID, Trigger.
		},
	}

	createdChild, err := apiServer.Store.CreateSession(ctx, *child)
	if err != nil {
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to create child session: %v", err))
	}

	// Copy the parent's interaction history into the child as actual
	// interaction rows, marked with Trigger=fork_inherited. This makes
	// the fork a self-contained snapshot: a fork-of-fork inherits the
	// full ancestry by copying the immediate parent's history (which
	// already contains everything the grandparent had). The chat panel
	// can therefore render a forked session by reading just its own
	// interactions — no chain-walking, no cross-session fetches.
	//
	// Skip the parent's own fork_seed and fork_handoff entries — both
	// are synthetic system markers tied to the *previous* fork point.
	// The child gets a fresh fork_seed/fork_handoff pair below pointing
	// at this fork. The parent's *inherited* rows (Trigger=fork_inherited)
	// and *handoff replies* (the agent's response to the previous
	// handoff) ARE copied so chain depth ≥ 2 keeps the full history.
	for _, in := range parentInteractions {
		if in == nil {
			continue
		}
		if in.Trigger == types.InteractionTriggerForkSeed ||
			in.Trigger == types.InteractionTriggerForkHandoff {
			continue
		}
		copyInteraction := *in
		copyInteraction.ID = "" // let the store mint a fresh ID
		copyInteraction.SessionID = createdChild.ID
		copyInteraction.GenerationID = createdChild.GenerationID
		copyInteraction.Trigger = types.InteractionTriggerForkInherited
		if _, err := apiServer.Store.CreateInteraction(ctx, &copyInteraction); err != nil {
			return nil, system.NewHTTPError500(fmt.Sprintf("failed to copy parent interaction %s: %v", in.ID, err))
		}
	}

	// fork_seed interaction. Its ResponseMessage still carries the
	// parent's serialized transcript so maybePrependTranscript can
	// inject it into the child's first outgoing message — the agent
	// (Zed thread is fresh) needs this prepend to receive the context;
	// the inherited rows above are for UI display, not for Zed state.
	// The fork_seed also serves as the visual divider between inherited
	// history and the child's own future turns.
	seedInteraction := &types.Interaction{
		Created:         now,
		Updated:         now,
		SessionID:       createdChild.ID,
		UserID:          createdChild.Owner,
		GenerationID:    createdChild.GenerationID,
		Mode:            types.SessionModeInference,
		Trigger:         types.InteractionTriggerForkSeed,
		State:           types.InteractionStateComplete,
		PromptMessage:   fmt.Sprintf("Session forked from %s at turn %d", parent.ID, completedCount),
		ResponseMessage: transcript,
		Provenance:      types.TriggeredBySystemTurn(types.SystemTurnSessionForked, forker),
	}
	if _, err := apiServer.Store.CreateInteraction(ctx, seedInteraction); err != nil {
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to create fork_seed interaction: %v", err))
	}

	// Auto-fire a synthetic handoff turn so the new agent loads the
	// prior context *before* the user sends their first real message —
	// otherwise Zed's thread is empty on the child until the user
	// prompts (and the "all the prior text streams in" sensation only
	// happens because the LLM is reading the prepended transcript on
	// that first call). Creating it in Waiting state means the existing
	// reconnect resume path delivers it as soon as the agent
	// websocket connects; maybePrependTranscript fires on it (same as
	// any other first-message-on-a-forked-session) and prepends the
	// transcript. The prompt is short and meaningful so the agent's
	// acknowledgment is a useful confirmation, not noise.
	//
	// Labels include app name + framework + model so the new agent can
	// distinguish itself from a sibling that happens to share the same
	// framework (e.g. two Claude Code apps with different models —
	// "you are claude_code; previous was claude_code" was useless).
	prevLabel := apiServer.agentDescriptor(ctx, parent.ParentApp, parent.Metadata.CodeAgentRuntime, parent.ModelName, "the previous agent")
	newLabel := apiServer.agentDescriptor(ctx, childAppID, targetRuntime, parent.ModelName, "the new agent")
	handoffPrompt := fmt.Sprintf(
		"[System handoff: a new agent has just been switched in to continue this conversation.\n\n"+
			"You are now: %s\nPrevious agent: %s\n\n"+
			"The full prior conversation transcript is included above. Please briefly acknowledge "+
			"that you've reviewed it and are ready to continue — keep the acknowledgment to one or "+
			"two sentences so the user can pick up with their next message.]",
		newLabel, prevLabel,
	)
	handoffInteraction := &types.Interaction{
		Created:       now,
		Updated:       now,
		SessionID:     createdChild.ID,
		UserID:        createdChild.Owner,
		GenerationID:  createdChild.GenerationID,
		Mode:          types.SessionModeInference,
		Trigger:       types.InteractionTriggerForkHandoff,
		State:         types.InteractionStateWaiting,
		PromptMessage: handoffPrompt,
		Provenance:    types.TriggeredBySystemTurn(types.SystemTurnForkHandoff, forker),
	}
	if _, err := apiServer.Store.CreateInteraction(ctx, handoffInteraction); err != nil {
		// Best-effort: a failed handoff just degrades to the previous
		// "cold until first user message" behaviour. Don't fail the fork.
		log.Warn().Err(err).
			Str("child_session_id", createdChild.ID).
			Msg("fork: failed to create handoff interaction; child will warm up on user's first message instead")
	}

	// Mark parent paused. Done AFTER the child exists so a transient pause-update
	// failure doesn't leave us with a child whose parent is still live.
	parent.Metadata.Paused = true
	parent.Metadata.PausedReason = fmt.Sprintf("forked_to:%s", createdChild.ID)
	parent.Metadata.PausedAt = now
	if _, err := apiServer.Store.UpdateSession(ctx, *parent); err != nil {
		// Surface as 500 but don't roll back the child — the child is valid;
		// the user can retry the pause later or it can be done lazily.
		log.Error().Err(err).
			Str("parent_session_id", parent.ID).
			Str("child_session_id", createdChild.ID).
			Msg("fork: failed to mark parent paused after child creation")
		return nil, system.NewHTTPError500(fmt.Sprintf("child created (%s) but failed to pause parent: %v", createdChild.ID, err))
	}

	// Re-point any SpecTask that was tracking the parent session at the
	// child. Without this the spec-task page keeps loading the now-paused
	// parent and the user lands on the "this session is paused" banner
	// every time they revisit the task — the fork effectively orphans
	// itself. After the re-point, the spec task's chat panel mounts on
	// the active child; the parent is still reachable through the
	// ForkBadge on the child for users who want to inspect history.
	apiServer.repointSpecTasksToChild(ctx, parent.ID, createdChild)

	// Stop the parent's desktop container BEFORE provisioning the
	// child's. Two reasons:
	//   1. max_concurrent_desktops is a real cap (default 2). Without
	//      freeing the parent's slot, a fork from a user already at the
	//      limit would queue or fail at the child-provision step.
	//   2. The parent is now a paused/frozen checkpoint — keeping its
	//      desktop running burns RAM/CPU/GPU for no reason. If the user
	//      ever revisits the parent the existing "Start desktop" button
	//      brings it back; the data is on disk via the just-pushed
	//      commit, not in-memory in the dead container.
	// Best-effort: log a warning on failure but proceed with the fork.
	// A stranded parent desktop is annoying (and the idle reaper will
	// pick it up eventually) but shouldn't block the user from getting
	// to their new agent.
	if apiServer.externalAgentExecutor != nil {
		if stopErr := apiServer.externalAgentExecutor.StopDesktop(ctx, parent.ID); stopErr != nil {
			log.Warn().Err(stopErr).
				Str("parent_session_id", parent.ID).
				Msg("fork: failed to stop parent desktop; idle reaper will clean up eventually")
		} else {
			log.Info().
				Str("parent_session_id", parent.ID).
				Msg("fork: stopped parent desktop to free quota for child")
		}
	}

	// Provision the desktop for the child. Same path as initial session start.
	if err := apiServer.provisionForkedSessionDesktop(ctx, user, createdChild); err != nil {
		// As above, leave the child row in place — its desktop can be started on
		// next access via the normal autoStartDevContainerForSession path. Log
		// loudly so the user sees the surface error.
		log.Error().Err(err).
			Str("child_session_id", createdChild.ID).
			Msg("fork: failed to provision child desktop; child will be started lazily")
	}

	log.Info().
		Str("parent_session_id", parent.ID).
		Str("child_session_id", createdChild.ID).
		Str("target_runtime", string(targetRuntime)).
		Int("seed_completed_count", completedCount).
		Int("seed_transcript_len", len(transcript)).
		Msg("fork: created child session, paused parent")

	return createdChild, nil
}

// repointSpecTasksToChild finds any SpecTask whose PlanningSessionID points
// at the just-paused parent and updates it to point at the freshly-forked
// child. Best-effort: failures are logged but do not abort the fork — the
// child + parent rows are already consistent and the user can manually
// navigate via the ForkBadge if the re-point silently fails.
func (apiServer *HelixAPIServer) repointSpecTasksToChild(
	ctx context.Context,
	parentSessionID string,
	child *types.Session,
) {
	tasks, err := apiServer.Store.ListSpecTasks(ctx, &types.SpecTaskFilters{
		PlanningSessionID: parentSessionID,
	})
	if err != nil {
		log.Warn().Err(err).
			Str("parent_session_id", parentSessionID).
			Str("child_session_id", child.ID).
			Msg("fork: failed to look up spec tasks pointing at parent; chat panel may still show paused parent")
		return
	}
	if len(tasks) == 0 {
		return // standalone session — no spec task to re-point
	}
	for _, task := range tasks {
		if task == nil {
			continue
		}
		oldSessionID := task.PlanningSessionID
		task.PlanningSessionID = child.ID
		if err := apiServer.Store.UpdateSpecTask(ctx, task); err != nil {
			log.Warn().Err(err).
				Str("spec_task_id", task.ID).
				Str("parent_session_id", parentSessionID).
				Str("child_session_id", child.ID).
				Msg("fork: failed to re-point spec task to child; chat panel may still show paused parent")
			continue
		}
		log.Info().
			Str("spec_task_id", task.ID).
			Str("old_session_id", oldSessionID).
			Str("new_session_id", child.ID).
			Msg("fork: re-pointed spec task to child session")
	}
}

// provisionForkedSessionDesktop mirrors the desktop-startup branch of
// startChatSessionHandler for forked sessions. Kept separate so the fork
// path is easy to read and so a desktop failure can degrade gracefully
// (the child row is already persisted; lazy startup will pick it up).
func (apiServer *HelixAPIServer) provisionForkedSessionDesktop(
	ctx context.Context,
	user *types.User,
	child *types.Session,
) error {
	if apiServer.externalAgentExecutor == nil {
		return fmt.Errorf("external agent executor unavailable")
	}

	zedAgent := &types.DesktopAgent{
		OrganizationID: child.OrganizationID,
		ProjectID:      child.ProjectID,
		SessionID:      child.ID,
		UserID:         user.ID,
		Input:          "Continue forked session",
		ProjectPath:    "workspace",
		// SpecTaskID lets the container's startup script look up the
		// task's branch_name via the API and check it out — without
		// this the clone defaults to HEAD (main) and the new agent
		// can't see the in-progress work that was just pushed to the
		// feature branch by the pre-fork commit safety net.
		SpecTaskID: child.Metadata.SpecTaskID,
	}

	// If this is a task session, resolve the authoritative task and verify
	// the runtime owner before repository lookup, token minting or desktop
	// provisioning. The actor who requested the fork cannot lend their own
	// project access to the child session's owner.
	// Populate WorkingBranch directly so the container doesn't have to
	// do the API lookup. The SpecTaskID env var still goes through as
	// a fallback for any startup-script code path that prefers it.
	// Uses resolveExpectedBranch so we fall back to the generated
	// default when BranchName hasn't been materialised yet.
	if child.Metadata.SpecTaskID != "" {
		specTask, err := apiServer.Store.GetSpecTask(ctx, child.Metadata.SpecTaskID)
		if err != nil {
			return fmt.Errorf("load spec task %s: %w", child.Metadata.SpecTaskID, err)
		}
		if specTask == nil {
			return fmt.Errorf("load spec task %s: task not found", child.Metadata.SpecTaskID)
		}
		if err := apiServer.authorizeSpecTaskExecutionAs(ctx, specTask, child.Owner); err != nil {
			return fmt.Errorf("authorize task session owner: %w", err)
		}
		if resolved := resolveExpectedBranch(specTask); resolved != "" {
			zedAgent.WorkingBranch = resolved
			zedAgent.BranchMode = string(types.BranchModeExisting)
			if specTask.BaseBranch != "" {
				zedAgent.BaseBranch = specTask.BaseBranch
			}
		}
	}

	if child.ProjectID != "" {
		projectRepos, repoErr := apiServer.Controller.Options.Store.ListGitRepositories(ctx, &types.ListGitRepositoriesRequest{
			ProjectID: child.ProjectID,
		})
		if repoErr == nil && len(projectRepos) > 0 {
			zedAgent.RepositoryIDs = make([]string, 0, len(projectRepos))
			for _, repo := range projectRepos {
				if repo.ID != "" {
					zedAgent.RepositoryIDs = append(zedAgent.RepositoryIDs, repo.ID)
				}
			}
			if project, projErr := apiServer.Controller.Options.Store.GetProject(ctx, child.ProjectID); projErr == nil && project != nil {
				primaryRepoID := project.DefaultRepoID
				if primaryRepoID == "" {
					primaryRepoID = projectRepos[0].ID
				}
				zedAgent.PrimaryRepositoryID = primaryRepoID
			}
		}
	}

	if child.Metadata.ExternalAgentConfig != nil {
		cfg := child.Metadata.ExternalAgentConfig
		if cfg.DisplayWidth > 0 {
			zedAgent.DisplayWidth = cfg.DisplayWidth
		}
		if cfg.DisplayHeight > 0 {
			zedAgent.DisplayHeight = cfg.DisplayHeight
		}
		if cfg.DisplayRefreshRate > 0 {
			zedAgent.DisplayRefreshRate = cfg.DisplayRefreshRate
		}
		if cfg.Resolution != "" {
			zedAgent.Resolution = cfg.Resolution
		}
		if cfg.ZoomLevel > 0 {
			zedAgent.ZoomLevel = cfg.ZoomLevel
		}
		if cfg.DesktopType != "" {
			zedAgent.DesktopType = cfg.DesktopType
		}
	}

	sessionOwner := child.Owner
	zedAgent.OnBeforeCreate = func(hookCtx context.Context, a *types.DesktopAgent) error {
		return apiServer.addUserAPITokenToAgent(hookCtx, a, sessionOwner)
	}

	agentResp, err := apiServer.externalAgentExecutor.StartDesktop(ctx, zedAgent)
	if err != nil {
		return fmt.Errorf("StartDesktop: %w", err)
	}
	if agentResp == nil {
		return nil
	}
	if agentResp.DevContainerID != "" || agentResp.SandboxID != "" {
		freshChild, fetchErr := apiServer.Store.GetSession(ctx, child.ID)
		if fetchErr != nil {
			return fmt.Errorf("re-fetch after StartDesktop: %w", fetchErr)
		}
		freshChild.Metadata.DevContainerID = agentResp.DevContainerID
		freshChild.SandboxID = agentResp.SandboxID
		if _, err := apiServer.Store.UpdateSession(ctx, *freshChild); err != nil {
			return fmt.Errorf("persist container info: %w", err)
		}
	}
	return nil
}

// agentDescriptor renders a short, human-readable label for an agent
// used in the auto-handoff prompt — designed so two apps that share a
// framework but differ in model are clearly distinguishable. Format:
//
//	"AppName" (framework runtime, model claude-sonnet-4-5)
//
// Falls back through tighter combinations when any field is missing:
//   - app lookup fails or has no zed_external assistant → just runtime
//     and the session's ModelName
//   - everything missing → the supplied `fallback` ("the new agent"
//     etc.) so the prompt never reads "you are ()."
func (apiServer *HelixAPIServer) agentDescriptor(
	ctx context.Context,
	appID string,
	runtime types.CodeAgentRuntime,
	fallbackModel string,
	fallback string,
) string {
	name := ""
	framework := string(runtime)
	model := fallbackModel

	if appID != "" {
		if app, err := apiServer.Store.GetApp(ctx, appID); err == nil && app != nil {
			if app.Config.Helix.Name != "" {
				name = app.Config.Helix.Name
			}
			// Prefer the zed_external assistant's config for runtime
			// and model — that's the most specific source we have.
			for _, asst := range app.Config.Helix.Assistants {
				if asst.AgentType != types.AgentTypeZedExternal {
					continue
				}
				if string(asst.CodeAgentRuntime) != "" {
					framework = string(asst.CodeAgentRuntime)
				}
				if asst.Model != "" {
					model = asst.Model
				}
				break
			}
		}
	}

	parts := []string{}
	if name != "" {
		parts = append(parts, fmt.Sprintf("%q", name))
	}
	extras := []string{}
	if framework != "" {
		extras = append(extras, "framework "+framework)
	}
	if model != "" {
		extras = append(extras, "model "+model)
	}
	if len(extras) > 0 {
		parts = append(parts, "("+strings.Join(extras, ", ")+")")
	}

	if len(parts) == 0 {
		return fallback
	}
	return strings.Join(parts, " ")
}
