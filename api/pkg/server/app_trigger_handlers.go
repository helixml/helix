package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/notification"
	"github.com/helixml/helix/api/pkg/orgstore"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/trigger/cron"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
)

// requireTriggerAgentKind reports whether triggers may be attached to this agent.
//
// Both Helix and coding agents qualify. A cron trigger's default action runs the
// input as a session against a Helix agent; Action="spec_task" instead creates a spec
// task, and spec tasks REQUIRE a coding agent (see requireAgentKind in
// spec_driven_task_handlers.go). Pinning this surface to helix_agent alone therefore
// banned exactly the triggers that fire spec tasks — which HelixOS's bot schedules all
// are. The effect was not that they stopped running: already-created triggers kept
// firing, and became impossible to create, edit or disable through the API (spec 002867).
func requireTriggerAgentKind(app *types.Agent) error {
	if app == nil {
		return fmt.Errorf("agent is required")
	}
	switch app.AgentKind {
	case types.AgentKindHelix, types.AgentKindCoding:
		return nil
	default:
		return fmt.Errorf("agent triggers require agent kind %q or %q, got %q",
			types.AgentKindHelix, types.AgentKindCoding, app.AgentKind)
	}
}

// authorizeUserToTrigger allows a trigger's creator, or anyone who may delete the app
// it is attached to, to modify or remove it.
//
// The app arm matters: a trigger can outlive its creator's access (a rotated service
// key, a person who left), and without it such a trigger can never be cleaned up by
// anyone while the cron scheduler goes on firing it.
func (s *HelixAPIServer) authorizeUserToTrigger(ctx context.Context, user *types.User, trigger *types.TriggerConfiguration) error {
	if trigger.Owner == user.ID && user.ProjectID == "" && user.OrganizationID == "" {
		return nil
	}
	app, err := s.Store.GetApp(ctx, trigger.AppID)
	if trigger.Owner == user.ID {
		// The creator shortcut must not carry a scoped key past its scope:
		// the trigger runs as an agent the key's project may not use, in an
		// organization (the agent's) the key may not reach.
		if err != nil {
			return fmt.Errorf("%w: %v", errProjectScopedKey, err)
		}
		if !callerOwns(user, trigger.Owner, app.OrganizationID) {
			return orgstore.ErrKeyOrgScope
		}
		return s.enforceKeyAppScope(ctx, user, app, types.ActionUpdate)
	}
	if err != nil {
		return fmt.Errorf("could not load the agent this trigger belongs to: %w", err)
	}
	return s.authorizeUserToApp(ctx, user, app, types.ActionDelete)
}

// listTriggers godoc
// @Summary List all triggers configurations for either user or the org or user within an org
// @Description List all triggers configurations for either user or the org or user within an org
// @Tags    agents
// @Success 200 {array} types.TriggerConfiguration
// @Param org_id query string false "Organization ID"
// @Param trigger_type query string false "Trigger type, defaults to 'cron'"
// @Router /api/v1/triggers [get]
// @Security BearerAuth
// checkTriggerRecipients rejects a cron trigger whose notification emails
// include addresses Helix would not deliver to: each must belong to the
// trigger owner or a member of the app's organization (the same rule
// notification.CheckRecipients applies when sending).
func (s *HelixAPIServer) checkTriggerRecipients(ctx context.Context, ownerID, orgID string, trigger *types.Trigger) *system.HTTPError {
	if trigger.Cron == nil || len(trigger.Cron.Emails) == 0 {
		return nil
	}
	_, rejected := notification.CheckRecipients(ctx, s.Store, ownerID, orgID, trigger.Cron.Emails)
	if len(rejected) == 0 {
		return nil
	}
	return system.NewHTTPError400(fmt.Sprintf(
		"Notification emails must belong to you or to members of the agent's organization. Not allowed: %s",
		strings.Join(rejected, ", ")))
}

// isScopedTriggerCaller reports whether the caller authenticated with a
// credential scoped to an organization, project, session, spec task, or app
// (or a non-API key type). Only an unscoped personal caller (browser session
// or personal API key) may view trigger secrets.
func isScopedTriggerCaller(user *types.User) bool {
	if user == nil || user.ID == "" {
		return true
	}
	if user.OrganizationID != "" || isAgentScopedKey(user) || user.AppID != "" {
		return true
	}
	if user.TokenType == types.TokenTypeAPIKey &&
		user.APIKeyType != types.APIkeytypeAPI &&
		user.APIKeyType != types.APIkeytypeNone {
		return true
	}
	return false
}

// canViewTriggerSecrets reports whether user is the personal owner of trigger
// and holds an unscoped credential entitled to see its webhook/integration
// secrets.
func canViewTriggerSecrets(user *types.User, trigger *types.TriggerConfiguration) bool {
	if user == nil || trigger == nil || user.ID == "" || trigger.Owner != user.ID {
		return false
	}
	return !isScopedTriggerCaller(user)
}

// redactTriggerConfiguration returns a copy of triggerConfig with webhook and
// integration secrets removed or masked. Sub-trigger structs are copied so
// shared objects are never mutated.
func redactTriggerConfiguration(triggerConfig *types.TriggerConfiguration) *types.TriggerConfiguration {
	if triggerConfig == nil {
		return nil
	}
	out := *triggerConfig
	out.WebhookURL = ""

	if out.Trigger.AzureDevOps != nil {
		ado := *out.Trigger.AzureDevOps
		ado.WebhookSecret = ""
		out.Trigger.AzureDevOps = &ado
	}
	if out.Trigger.Slack != nil {
		slack := *out.Trigger.Slack
		if slack.AppToken != "" {
			slack.AppToken = maskedSecret
		}
		if slack.BotToken != "" {
			slack.BotToken = maskedSecret
		}
		out.Trigger.Slack = &slack
	}
	if out.Trigger.Teams != nil {
		teams := *out.Trigger.Teams
		if teams.AppPassword != "" {
			teams.AppPassword = maskedSecret
		}
		out.Trigger.Teams = &teams
	}
	if out.Trigger.Crisp != nil {
		crisp := *out.Trigger.Crisp
		if crisp.Token != "" {
			crisp.Token = maskedSecret
		}
		out.Trigger.Crisp = &crisp
	}

	return &out
}

// prepareTriggerForResponse prepares a trigger for an API response: only a
// personal owner entitled to manage the trigger receives backfilled webhook
// secrets, a tokenized WebhookURL, and unredacted integration tokens. All
// other callers receive a redacted copy without secrets or a webhook token.
func (s *HelixAPIServer) prepareTriggerForResponse(ctx context.Context, user *types.User, trigger *types.TriggerConfiguration, allowBackfill bool) *types.TriggerConfiguration {
	if trigger == nil {
		return nil
	}
	if canViewTriggerSecrets(user, trigger) {
		if allowBackfill {
			trigger = s.backfillWebhookTriggerSecret(ctx, trigger)
		}
		s.populateWebhookTriggerURL(trigger)
		return trigger
	}
	redacted := redactTriggerConfiguration(trigger)
	s.populateWebhookTriggerURL(redacted)
	return redacted
}

func (s *HelixAPIServer) listTriggers(_ http.ResponseWriter, r *http.Request) ([]*types.TriggerConfiguration, *system.HTTPError) {
	ctx := r.Context()
	user := getRequestUser(r)
	if user == nil {
		return nil, system.NewHTTPError401("user not found")
	}

	orgID := strings.TrimSpace(r.URL.Query().Get("org_id"))
	// Org-scoped API keys default to their own organization when org_id is
	// omitted (matching listAgents/listProjects/listSessions). Agent-scoped
	// keys (project/session/spec-task/task-confined) and app keys do not
	// default here: omitting org_id hits the personal-listing denial below.
	if orgID == "" && user.OrganizationID != "" && !isAgentScopedKey(user) && user.AppID == "" {
		orgID = user.OrganizationID
	}

	var keyProject *types.Project
	if orgID != "" {
		if isAgentScopedKey(user) && user.ProjectID == "" && user.OrganizationID == "" {
			return nil, system.NewHTTPError403(errSessionScopedKey.Error())
		}
		org, err := s.lookupOrg(ctx, orgID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, system.NewHTTPError404("organization not found")
			}
			return nil, system.NewHTTPError500("failed to look up organization")
		}
		orgID = org.ID

		if err := orgstore.EnforceKeyOrgScope(user, orgID); err != nil {
			return nil, system.NewHTTPError404("organization not found")
		}
		if _, err := s.authorizeOrgMember(ctx, user, orgID); err != nil {
			if isOutsideTenant(err) {
				return nil, system.NewHTTPError404("organization not found")
			}
			return nil, system.NewHTTPError500("failed to check organization membership")
		}
		if user.ProjectID != "" {
			keyProject, err = s.Store.GetProject(ctx, user.ProjectID)
			if err != nil || keyProject == nil || keyProject.OrganizationID != orgID {
				return nil, system.NewHTTPError403(errProjectScopedKey.Error())
			}
		}
	} else {
		// Personal trigger listings are outside any organization, project,
		// session, spec task or app scope: refuse non-personal scoped keys.
		if err := orgstore.EnforceKeyOrgScope(user, ""); err != nil {
			return nil, system.NewHTTPError403(err.Error())
		}
		if err := enforceKeyProjectScope(user, ""); err != nil {
			return nil, system.NewHTTPError403(err.Error())
		}
		if isAgentScopedKey(user) || user.AppID != "" {
			return nil, system.NewHTTPError403(errProjectScopedKey.Error())
		}
	}

	triggerTypeStr := r.URL.Query().Get("trigger_type")

	var triggerType types.TriggerType

	if triggerTypeStr != "" {
		triggerType = types.TriggerType(triggerTypeStr)
	} else {
		triggerType = types.TriggerTypeCron
	}

	triggers, err := s.Store.ListTriggerConfigurations(ctx, &store.ListTriggerConfigurationsQuery{
		OrganizationID: orgID,
		Owner:          user.ID,
		TriggerType:    triggerType,
	})
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	var filtered []*types.TriggerConfiguration

	for _, trigger := range triggers {
		if trigger.Owner != user.ID || trigger.OrganizationID != orgID {
			continue
		}
		if user.AppID != "" && trigger.AppID != user.AppID {
			continue
		}
		if keyProject != nil {
			app, err := s.Store.GetApp(ctx, trigger.AppID)
			if err != nil || app == nil {
				continue
			}
			if app.OrganizationID != orgID || !callerOwns(user, trigger.Owner, app.OrganizationID) {
				continue
			}
			if s.keyProjectAppScope(ctx, user, keyProject, app, types.ActionGet) != nil {
				continue
			}
		}

		// Populate next run information for cron triggers; webhook/integration
		// secrets are preserved only for a personal owner entitled to manage
		// the trigger.
		prepared := s.prepareTriggerForResponse(ctx, user, trigger, true)
		if prepared.Trigger.Cron != nil {
			prepared.OK = true
			prepared.Status = cron.NextRunFormatted(prepared.Trigger.Cron)
		}
		filtered = append(filtered, prepared)
	}

	return filtered, nil
}

// listAppTriggers godoc
// @Summary List agent triggers
// @Description List triggers for the agent
// @Tags    agents
// @Success 200 {array} types.TriggerConfiguration
// @Param agent_id path string true "Agent ID"
// @Router /api/v1/agents/{agent_id}/triggers [get]
// @Security BearerAuth
func (s *HelixAPIServer) listAppTriggers(_ http.ResponseWriter, r *http.Request) ([]*types.TriggerConfiguration, *system.HTTPError) {
	ctx := r.Context()
	id := mux.Vars(r)["agent_id"]
	user := getRequestUser(r)

	app, err := s.Store.GetApp(r.Context(), id)
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	// A caller who may delete the app manages it, and sees EVERY trigger attached to
	// it. Anyone else sees only the ones they created.
	//
	// The owner filter used to apply unconditionally, which made a trigger on your own
	// app invisible to you the moment someone else created it — and createAppTrigger
	// only requires ActionGet, so anyone who can read an app can attach one. Nothing
	// could then list it, so nothing could prune it, while the cron scheduler
	// (getCronAppsFromTriggers) kept firing it: it selects every enabled cron trigger
	// globally, with no owner filter at all. That gap is how 22 HelixOS bot schedules
	// went on creating spec tasks for months after their owner's API key was rotated
	// to a different user — the reconciler that was supposed to prune them had become
	// a different caller and could no longer see its own past work (spec 002867).
	manageErr := s.authorizeUserToApp(r.Context(), user, app, types.ActionDelete)
	canManage := manageErr == nil
	if !canManage {
		if err := s.authorizeUserToApp(r.Context(), user, app, types.ActionGet); err != nil {
			return nil, system.NewHTTPError403(manageErr.Error())
		}
	}

	query := &store.ListTriggerConfigurationsQuery{
		AppID:          id,
		OrganizationID: app.OrganizationID,
	}
	if !canManage {
		query.Owner = user.ID // Loading user created triggers
	}

	triggers, err := s.Store.ListTriggerConfigurations(ctx, query)
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	// Populate WebhookURL for applicable triggers, redacting secrets for
	// callers not entitled to manage them as personal owner.
	for idx := range triggers {
		triggers[idx] = s.prepareTriggerForResponse(ctx, user, triggers[idx], true)
	}

	return triggers, nil
}

// createAppTriggers godoc
// @Summary Create agent triggers
// @Description Create triggers for the agent. Used to create standalone trigger configurations such as cron tasks for agents that could be owned by a different user than the owner of the agent
// @Tags    agents
// @Success 200 {object} types.TriggerConfiguration
// @Param request body types.TriggerConfiguration true "Trigger configuration"
// @Router /api/v1/triggers [post]
// @Security BearerAuth
func (s *HelixAPIServer) createAppTrigger(_ http.ResponseWriter, r *http.Request) (*types.TriggerConfiguration, *system.HTTPError) {
	ctx := r.Context()
	user := getRequestUser(r)

	// Parse the request body to get trigger configurations
	var triggerConfig *types.TriggerConfiguration
	if err := json.NewDecoder(r.Body).Decode(&triggerConfig); err != nil {
		return nil, system.NewHTTPError400("Invalid request body")
	}

	if triggerConfig.AppID == "" {
		return nil, system.NewHTTPError400("App ID is required")
	}

	// Get the app to verify it exists and for authorization
	app, err := s.Store.GetApp(ctx, triggerConfig.AppID)
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	// Authorization is based only on whether the user can "read" the app as triggers
	// are owned by the user
	err = s.authorizeUserToApp(ctx, user, app, types.ActionGet)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}
	if err := requireTriggerAgentKind(app); err != nil {
		return nil, system.NewHTTPError400(err.Error())
	}

	// Set the app ID and organization ID
	triggerConfig.AppID = app.ID
	triggerConfig.OrganizationID = app.OrganizationID
	triggerConfig.Owner = user.ID
	triggerConfig.OwnerType = types.OwnerTypeUser

	if httpErr := s.checkTriggerRecipients(ctx, triggerConfig.Owner, triggerConfig.OrganizationID, &triggerConfig.Trigger); httpErr != nil {
		return nil, httpErr
	}

	if _, err := ensureWebhookTriggerSecret(&triggerConfig.Trigger, nil); err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	// Create the trigger configuration
	created, err := s.Store.CreateTriggerConfiguration(ctx, triggerConfig)
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	return s.prepareTriggerForResponse(ctx, user, created, false), nil
}

// deleteAppTriggers godoc
// @Summary Delete agent triggers
// @Description Delete triggers for the agent
// @Tags    agents
// @Success 200 {object} types.TriggerConfiguration
// @Param trigger_id path string true "Trigger ID"
// @Router /api/v1/triggers/{trigger_id} [delete]
// @Security BearerAuth
func (s *HelixAPIServer) deleteAppTrigger(_ http.ResponseWriter, r *http.Request) (*types.TriggerConfiguration, *system.HTTPError) {
	ctx := r.Context()
	user := getRequestUser(r)
	vars := mux.Vars(r)
	triggerID := vars["trigger_id"]

	// Get the trigger configuration to verify it exists. Looked up WITHOUT an owner
	// filter so an app's managers can clean up triggers other people attached to it;
	// authorization happens next.
	triggerConfig, err := s.Store.GetTriggerConfiguration(ctx, &store.GetTriggerConfigurationQuery{
		ID: triggerID,
	})
	if err != nil {
		return nil, system.NewHTTPError404("Trigger configuration not found")
	}

	if err := s.authorizeUserToTrigger(ctx, user, triggerConfig); err != nil {
		// 404 rather than 403: the previous owner-scoped lookup returned "not found"
		// for anyone else's trigger, and leaking existence to an unauthorized caller
		// would be a regression.
		return nil, system.NewHTTPError404("Trigger configuration not found")
	}

	// Delete the trigger configuration
	err = s.Store.DeleteTriggerConfiguration(ctx, triggerID)
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	// Return the deleted trigger configuration
	if !canViewTriggerSecrets(user, triggerConfig) {
		triggerConfig = redactTriggerConfiguration(triggerConfig)
	}
	return triggerConfig, nil
}

// updateAppTriggers godoc
// @Summary Update agent triggers
// @Description Update triggers for the agent, for example to change the cron schedule or enable/disable the trigger
// @Tags    agents
// @Success 200 {object} types.TriggerConfiguration
// @Param trigger_id path string true "Trigger ID"
// @Param request body types.TriggerConfiguration true "Trigger configuration"
// @Router /api/v1/triggers/{trigger_id} [put]
// @Security BearerAuth
func (s *HelixAPIServer) updateAppTrigger(_ http.ResponseWriter, r *http.Request) (*types.TriggerConfiguration, *system.HTTPError) {
	ctx := r.Context()
	user := getRequestUser(r)
	vars := mux.Vars(r)
	triggerID := vars["trigger_id"]

	// Parse the request body to get the updated trigger configuration
	var updatedTrigger types.TriggerConfiguration
	if err := json.NewDecoder(r.Body).Decode(&updatedTrigger); err != nil {
		return nil, system.NewHTTPError400("Invalid request body")
	}

	// Get the app to verify it exists and for authorization
	app, err := s.Store.GetApp(ctx, updatedTrigger.AppID)
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	// The body names the app the trigger should hang off after the update, so the
	// caller must be allowed to attach a trigger there — the same ActionGet bar
	// createAppTrigger applies. Authorization for the trigger ITSELF is separate and
	// happens below, against the app it currently belongs to.
	if err := s.authorizeUserToApp(ctx, user, app, types.ActionGet); err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}
	if err := requireTriggerAgentKind(app); err != nil {
		return nil, system.NewHTTPError400(err.Error())
	}

	// Get the existing trigger configuration. No owner filter here — a trigger's own
	// creator may not hold ActionUpdate on the app it hangs off (createAppTrigger only
	// asks for ActionGet), so filtering by owner AND demanding ActionUpdate left
	// triggers that literally nobody could edit or disable. Authorization is done
	// against the trigger below instead.
	existingTrigger, err := s.Store.GetTriggerConfiguration(ctx, &store.GetTriggerConfigurationQuery{
		ID: triggerID,
	})
	if err != nil {
		return nil, system.NewHTTPError404("Trigger configuration not found")
	}

	if err := s.authorizeUserToTrigger(ctx, user, existingTrigger); err != nil {
		return nil, system.NewHTTPError404("Trigger configuration not found")
	}

	// The trigger keeps its owner; its organization follows the target app.
	if httpErr := s.checkTriggerRecipients(ctx, existingTrigger.Owner, app.OrganizationID, &updatedTrigger.Trigger); httpErr != nil {
		return nil, httpErr
	}

	if _, err := ensureWebhookTriggerSecret(&updatedTrigger.Trigger, &existingTrigger.Trigger); err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	// Update the trigger configuration fields
	existingTrigger.Name = updatedTrigger.Name
	existingTrigger.Trigger = updatedTrigger.Trigger
	existingTrigger.Archived = updatedTrigger.Archived
	existingTrigger.Enabled = updatedTrigger.Enabled
	existingTrigger.AppID = updatedTrigger.AppID

	// Update the trigger configuration
	updated, err := s.Store.UpdateTriggerConfiguration(ctx, existingTrigger)
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	return s.prepareTriggerForResponse(ctx, user, updated, false), nil
}

// executeAppTrigger godoc
// @Summary Execute agent trigger
// @Description Update triggers for the agent, for example to change the cron schedule or enable/disable the trigger
// @Tags    agents
// @Success 200 {object} types.TriggerExecuteResponse
// @Param trigger_id path string true "Trigger ID"
// @Router /api/v1/triggers/{trigger_id}/execute [post]
// @Security BearerAuth
func (s *HelixAPIServer) executeAppTrigger(_ http.ResponseWriter, r *http.Request) (*types.TriggerExecuteResponse, *system.HTTPError) {
	ctx := r.Context()
	user := getRequestUser(r)
	vars := mux.Vars(r)
	triggerID := vars["trigger_id"]

	// Get the trigger configuration to verify it exists
	triggerConfig, err := s.Store.GetTriggerConfiguration(ctx, &store.GetTriggerConfigurationQuery{
		ID:    triggerID,
		Owner: user.ID,
	})
	if err != nil {
		return nil, system.NewHTTPError404("Trigger configuration not found")
	}

	app, err := s.Store.GetAppWithTools(ctx, triggerConfig.AppID)
	if err != nil {
		return nil, storeLookupError(err, "agent")
	}

	// Authorize user to execute triggers for this app
	err = s.authorizeUserToApp(ctx, user, app, types.ActionGet)
	if err != nil {
		log.Debug().Err(err).Str("trigger_id", triggerID).Msg("trigger execute refused")
		return nil, system.NewHTTPError403("not authorized to execute this trigger")
	}

	// A disabled or archived trigger stays off: the scheduler skips it, and a
	// manual run must not start the work the operator paused.
	if !triggerConfig.Enabled || triggerConfig.Archived {
		return nil, system.NewHTTPError409("trigger is disabled; enable it before running it")
	}
	if triggerConfig.Trigger.Cron == nil {
		return nil, system.NewHTTPError400("only scheduled (cron) triggers can be run manually")
	}

	actor, err := requestTurnProvenance(ctx, user)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}
	response, err := cron.ExecuteCronTask(ctx, s.Store, s.Controller, s.Controller.Options.Notifier, s.specDrivenTaskService, s, app, user.ID, triggerID, triggerConfig.Trigger.Cron, triggerConfig.Name, actor)
	if err != nil {
		log.Error().Err(err).Str("trigger_id", triggerID).Str("app_id", app.ID).Msg("manual trigger execution failed")
		if isModelResolutionError(err) {
			return nil, system.NewHTTPError422("the agent's model could not be resolved; check the model and provider configured for this agent")
		}
		return nil, system.NewHTTPError500("trigger execution failed")
	}

	return response, nil
}

// listTriggerExecutions godoc
// @Summary List trigger executions
// @Description List executions for the trigger
// @Tags    agents
// @Success 200 {array} types.TriggerExecution
// @Param trigger_id path string true "Trigger ID"
// @Param offset query int false "Offset"
// @Param limit query int false "Limit"
// @Router /api/v1/triggers/{trigger_id}/executions [get]
// @Security BearerAuth
func (s *HelixAPIServer) listTriggerExecutions(_ http.ResponseWriter, r *http.Request) ([]*types.TriggerExecution, *system.HTTPError) {
	ctx := r.Context()

	vars := mux.Vars(r)
	triggerID := vars["trigger_id"]

	user := getRequestUser(r)

	// Load trigger to verify it exists and for authorization
	trigger, err := s.Store.GetTriggerConfiguration(ctx, &store.GetTriggerConfigurationQuery{
		ID:    triggerID,
		Owner: user.ID,
	})
	if err != nil {
		return nil, system.NewHTTPError404("Trigger configuration not found")
	}
	if err := s.authorizeUserToTrigger(ctx, user, trigger); err != nil {
		return nil, system.NewHTTPError404("Trigger configuration not found")
	}

	offsetStr := r.URL.Query().Get("offset")
	limitStr := r.URL.Query().Get("limit")

	var (
		offset int
		limit  int
	)

	if offsetStr != "" {
		offset, err = strconv.Atoi(offsetStr)
		if err != nil {
			return nil, system.NewHTTPError400("Invalid offset")
		}
	}

	if limitStr != "" {
		limit, err = strconv.Atoi(limitStr)
		if err != nil {
			return nil, system.NewHTTPError400("Invalid limit")
		}
	}

	executions, err := s.Store.ListTriggerExecutions(ctx, &store.ListTriggerExecutionsQuery{
		TriggerID: triggerID,
		Offset:    offset,
		Limit:     limit,
	})
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	return executions, nil
}
