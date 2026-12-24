package server

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"encoding/base64"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/config"
	"github.com/helixml/helix/api/pkg/controller/knowledge"
	external_agent "github.com/helixml/helix/api/pkg/external-agent"
	"github.com/helixml/helix/api/pkg/filestore"
	"github.com/helixml/helix/api/pkg/netguard"
	"github.com/helixml/helix/api/pkg/oauth"
	"github.com/helixml/helix/api/pkg/org/application/lifecycle"
	orgaudit "github.com/helixml/helix/api/pkg/org/domain/audit"
	"github.com/helixml/helix/api/pkg/org/domain/orgchart"
	orgdomainstore "github.com/helixml/helix/api/pkg/org/domain/store"
	runtimehelix "github.com/helixml/helix/api/pkg/org/infrastructure/runtime/helix"
	"github.com/helixml/helix/api/pkg/orgstore"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/tools"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/robfig/cron/v3"
	"github.com/rs/zerolog/log"
)

// AlternativeModelOption represents a provider/model combination for fallback substitution
type AlternativeModelOption struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

// ModelClass represents a class of models with alternatives in order of preference
type ModelClass struct {
	Name         string                   `json:"name"`
	Alternatives []AlternativeModelOption `json:"alternatives"`
}

// ModelSubstitution represents a single model substitution that occurred
type ModelSubstitution struct {
	AssistantName    string `json:"assistant_name"`
	OriginalProvider string `json:"original_provider"`
	OriginalModel    string `json:"original_model"`
	NewProvider      string `json:"new_provider"`
	NewModel         string `json:"new_model"`
	Reason           string `json:"reason"`
}

// AgentCreateResponse extends the App type with additional creation metadata
type AgentCreateResponse struct {
	*types.Agent
	ModelSubstitutions []ModelSubstitution `json:"model_substitutions,omitempty"`
}

// Deprecated: use AgentCreateResponse.
type AppCreateResponse = AgentCreateResponse

// applyModelSubstitutions applies model substitutions to the app configuration
// Returns a list of substitutions that were made
func (s *HelixAPIServer) applyModelSubstitutions(ctx context.Context, user *types.User, app *types.Agent, modelClasses []ModelClass) ([]ModelSubstitution, error) {
	var substitutions []ModelSubstitution

	// Use the app-scoped endpoint list so organization agents only consider
	// organization and global providers.
	availableEndpoints, err := s.listEndpointsForApp(ctx, user.ID, app)
	if err != nil {
		log.Error().
			Err(err).
			Str("user_id", user.ID).
			Msg("Failed to get available providers for model substitution")
		return substitutions, err
	}

	// One predicate for all supported provider reference shapes. Provider
	// endpoint presets used to be stored as names such as "user/anthropic",
	// while global endpoints are now exposed as "anthropic". Treat those as
	// the same provider kind; DB-backed pe_ references must still match by ID.
	providerKnown := func(ref string) bool {
		if ref == "" {
			return false
		}
		for _, ep := range availableEndpoints {
			if ep.ID != "" && ep.ID == ref {
				return true
			}
			if types.CanonicalProviderName(ep.Name) == types.CanonicalProviderName(ref) {
				return true
			}
		}
		return false
	}

	log.Info().
		Str("user_id", user.ID).
		Int("available_endpoints", len(availableEndpoints)).
		Msg("Available providers for model substitution")

	// Apply substitutions to each assistant
	for i := range app.Config.Helix.Assistants {
		assistant := &app.Config.Helix.Assistants[i]

		log.Info().
			Str("user_id", user.ID).
			Str("assistant_name", assistant.Name).
			Str("original_provider", assistant.Provider).
			Str("original_model", assistant.Model).
			Str("agent_type", string(assistant.GetAgentType())).
			Msg("Processing assistant for model substitution")

		// Helper function to apply substitution for a provider/model pair
		applySubstitution := func(fieldName, originalProvider, originalModel string, setProvider func(string), setModel func(string)) {
			if originalProvider == "" || originalModel == "" {
				log.Debug().
					Str("user_id", user.ID).
					Str("assistant_name", assistant.Name).
					Str("field_name", fieldName).
					Str("original_provider", originalProvider).
					Str("original_model", originalModel).
					Msg("Skipping substitution for empty provider or model")
				return
			}
			if app.OrganizationID != "" && strings.HasPrefix(originalProvider, system.ProviderEndpointPrefix) && !providerKnown(originalProvider) {
				return
			}

			substitute := s.findModelSubstitution(originalProvider, originalModel, modelClasses, providerKnown)
			if substitute != nil {
				// Only record a substitution if the provider or model actually changed
				if substitute.Provider != originalProvider || substitute.Model != originalModel {
					log.Info().
						Str("user_id", user.ID).
						Str("assistant_name", assistant.Name).
						Str("field_name", fieldName).
						Str("original_provider", originalProvider).
						Str("original_model", originalModel).
						Str("substitute_provider", substitute.Provider).
						Str("substitute_model", substitute.Model).
						Msg("Applying model substitution")

					// Record the substitution
					substitutions = append(substitutions, ModelSubstitution{
						AssistantName:    assistant.Name,
						OriginalProvider: originalProvider,
						OriginalModel:    originalModel,
						NewProvider:      substitute.Provider,
						NewModel:         substitute.Model,
						Reason:           fmt.Sprintf("Original provider '%s' not available for %s", originalProvider, fieldName),
					})

					// Apply the substitution
					setProvider(substitute.Provider)
					setModel(substitute.Model)
				} else {
					log.Info().
						Str("user_id", user.ID).
						Str("assistant_name", assistant.Name).
						Str("field_name", fieldName).
						Str("original_provider", originalProvider).
						Str("original_model", originalModel).
						Msg("Original provider/model available, no substitution needed")
				}
			} else {
				log.Info().
					Str("user_id", user.ID).
					Str("assistant_name", assistant.Name).
					Str("field_name", fieldName).
					Str("original_provider", originalProvider).
					Str("original_model", originalModel).
					Msg("No substitution found for provider/model combination")
			}
		}

		if assistant.AgentType == types.AgentTypeHelixAgent {
			// Reasoning model
			applySubstitution("reasoning_model", assistant.ReasoningModelProvider, assistant.ReasoningModel,
				func(p string) { assistant.ReasoningModelProvider = p },
				func(m string) { assistant.ReasoningModel = m })

			// Generation model
			applySubstitution("generation_model", assistant.GenerationModelProvider, assistant.GenerationModel,
				func(p string) { assistant.GenerationModelProvider = p },
				func(m string) { assistant.GenerationModel = m })

			// Small reasoning model
			applySubstitution("small_reasoning_model", assistant.SmallReasoningModelProvider, assistant.SmallReasoningModel,
				func(p string) { assistant.SmallReasoningModelProvider = p },
				func(m string) { assistant.SmallReasoningModel = m })

			// Small generation model
			applySubstitution("small_generation_model", assistant.SmallGenerationModelProvider, assistant.SmallGenerationModel,
				func(p string) { assistant.SmallGenerationModelProvider = p },
				func(m string) { assistant.SmallGenerationModel = m })
		} else {
			// Main provider/model for non-agent assistants.
			applySubstitution("provider/model", assistant.Provider, assistant.Model,
				func(p string) { assistant.Provider = p },
				func(m string) { assistant.Model = m })
		}
	}

	return substitutions, nil
}

func normalizeHelixAgentAssistantSpecs(app *types.Agent) {
	if app == nil {
		return
	}
	for idx := range app.Config.Helix.Assistants {
		assistant := &app.Config.Helix.Assistants[idx]
		if assistant.AgentType != types.AgentTypeHelixAgent {
			continue
		}
		assistant.Provider = ""
		assistant.Model = ""
	}
}

// findModelSubstitution finds the first available model from the alternatives list.
// providerKnown is a case-insensitive predicate over the actor-visible
// providers (env globals + DB-backed user/org).
func (s *HelixAPIServer) findModelSubstitution(originalProvider, originalModel string, modelClasses []ModelClass, providerKnown func(string) bool) *AlternativeModelOption {
	if providerKnown(originalProvider) {
		return nil
	}

	for _, class := range modelClasses {
		found := false
		for _, alt := range class.Alternatives {
			if alt.Provider == originalProvider && alt.Model == originalModel {
				found = true
				break
			}
		}
		if !found {
			continue
		}
		for _, alt := range class.Alternatives {
			if providerKnown(alt.Provider) {
				return &alt
			}
		}
		return nil
	}

	return nil
}

// listAgents godoc
// @Summary List agents
// @Description List agents for the user. Agents are pre-configured to spawn sessions with specific tools and config.
// @Tags    agents
// @Success 200 {array} types.Agent
// @Param organization_id query string false "Organization ID"
// @Router /api/v1/agents [get]
// @Security BearerAuth
func (s *HelixAPIServer) listAgents(_ http.ResponseWriter, r *http.Request) ([]*types.Agent, *system.HTTPError) {
	ctx := r.Context()
	user := getRequestUser(r)
	orgID := r.URL.Query().Get("organization_id") // If filtering for a specific organization
	if orgID == "" && user.TokenType == types.TokenTypeAPIKey {
		orgID = user.OrganizationID
	}

	if orgID != "" {
		orgApps, err := s.listOrganizationApps(ctx, user, orgID)
		if err != nil {
			return nil, err
		}

		orgApps = s.populateAppOwner(ctx, orgApps)
		s.redactAppsForUser(ctx, user, orgApps)

		return orgApps, nil
	}

	userApps, err := s.Store.ListApps(ctx, &store.ListAppsQuery{
		Owner:     user.ID,
		OwnerType: user.Type,
	})
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	// remove global apps from the list in case this is the admin user who created the global app
	// A project-scoped key sees only its project's agents.
	var keyProject *types.Project
	if user.ProjectID != "" {
		keyProject, err = s.Store.GetProject(ctx, user.ProjectID)
		if err != nil {
			return nil, system.NewHTTPError403(errProjectScopedKey.Error())
		}
	}
	nonGlobalUserApps := []*types.Agent{}
	for _, app := range userApps {
		if app.Global {
			continue
		}
		if keyProject != nil && s.keyProjectAppScope(ctx, user, keyProject, app, types.ActionGet) != nil {
			continue
		}
		nonGlobalUserApps = append(nonGlobalUserApps, app)
	}

	globalApps, err := s.Store.ListApps(r.Context(), &store.ListAppsQuery{
		Global: true,
	})
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	allApps := append(nonGlobalUserApps, globalApps...)

	filteredApps := s.populateAppOwner(ctx, allApps)
	s.redactAppsForUser(ctx, user, filteredApps)

	return filteredApps, nil
}

// redactAppsForUser masks credentials in every listed agent the caller may
// not edit.
func (s *HelixAPIServer) redactAppsForUser(ctx context.Context, user *types.User, apps []*types.Agent) {
	for _, app := range apps {
		s.redactAppForUser(ctx, user, app)
	}
}

func (s *HelixAPIServer) populateAppOwner(ctx context.Context, apps []*types.Agent) []*types.Agent {
	userMap := make(map[string]*types.User)

	for _, app := range apps {
		// Populate the user map if the user is not already in the map
		if _, ok := userMap[app.Owner]; !ok {
			appOwner, err := s.Store.GetUser(ctx, &store.GetUserQuery{ID: app.Owner})
			if err != nil {
				continue
			}

			userMap[app.Owner] = appOwner
		}
	}

	// Assign the user to the app
	for _, app := range apps {
		user, ok := userMap[app.Owner]
		if !ok {
			app.User = types.User{}
			continue
		}

		app.User = *user
		scrubUserCredentials(&app.User)
	}

	return apps
}

// listOrganizationApps lists apps for an organization based on the user's access grants
func (s *HelixAPIServer) listOrganizationApps(ctx context.Context, user *types.User, orgID string) ([]*types.Agent, *system.HTTPError) {
	orgMembership, err := s.authorizeOrgMember(ctx, user, orgID)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	apps, err := s.Store.ListApps(ctx, &store.ListAppsQuery{
		OrganizationID: orgID,
	})
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	// Org owners see all apps, unless their key is confined to one project
	if orgMembership.Role == types.OrganizationRoleOwner && user.ProjectID == "" {
		return apps, nil
	}

	// Non-owners only see apps they have access to (direct access or via project)
	var authorizedApps []*types.Agent
	for _, app := range apps {
		if err := s.authorizeUserToApp(ctx, user, app, types.ActionGet); err != nil {
			continue
		}
		authorizedApps = append(authorizedApps, app)
	}

	return authorizedApps, nil
}

func isSpecTaskSelectableAgent(app *types.Agent) bool {
	return app != nil && app.AgentKind == types.AgentKindCoding
}

func requireAgentKind(app *types.Agent, expectedKind, surface string) error {
	if app == nil {
		return fmt.Errorf("agent is required")
	}
	if app.AgentKind != expectedKind {
		return fmt.Errorf("%s requires agent kind %q, got %q", surface, expectedKind, app.AgentKind)
	}
	return nil
}

// createAgent godoc
// @Summary Create new agent
// @Description Create new agent. Helix agents are configured with tools and knowledge. Supports both legacy format and new structured format with YAML config.
// @Tags    agents

// @Success 200 {object} AgentCreateResponse
// @Param request    body types.Agent true "Request body with agent configuration. Can be legacy Agent format or structured format with organization_id, global, and yaml_config fields.")
// @Router /api/v1/agents [post]
// @Security BearerAuth
func (s *HelixAPIServer) createAgent(_ http.ResponseWriter, r *http.Request) (*AgentCreateResponse, *system.HTTPError) {
	user := getRequestUser(r)
	ctx := r.Context()

	// Keys minted for a project, session or spec task (such as sandbox keys)
	// are confined to their project's existing agents and may not create new
	// agents.
	if isAgentScopedKey(user) {
		return nil, system.NewHTTPError403("project- and session-scoped keys cannot create agents")
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, system.NewHTTPError400(fmt.Sprintf("failed to read request body, error: %s", err))
	}

	// Try to unmarshal as structured request first
	var structuredReq struct {
		OrganizationID string                 `json:"organization_id"`
		Global         bool                   `json:"global"`
		YamlConfig     map[string]interface{} `json:"yaml_config"`
		ModelClasses   []ModelClass           `json:"model_classes"`
	}

	var app *types.Agent
	var modelClasses []ModelClass

	// Try structured format first
	if err := json.Unmarshal(body, &structuredReq); err == nil && structuredReq.YamlConfig != nil {
		// Use shared config processor
		helixConfig, err := config.ProcessJSONConfig(structuredReq.YamlConfig)
		if err != nil {
			return nil, system.NewHTTPError400(fmt.Sprintf("failed to process YAML config: %s", err))
		}

		// Build the app structure
		app = &types.Agent{
			OrganizationID: structuredReq.OrganizationID,
			Global:         structuredReq.Global,
			Config: types.AgentConfig{
				Helix:          *helixConfig,
				Secrets:        make(map[string]string),
				AllowedDomains: []string{},
			},
		}

		// Store model classes for later use
		modelClasses = structuredReq.ModelClasses

	} else {
		// Fall back to legacy format
		if err := json.Unmarshal(body, &app); err != nil {
			return nil, jsonDecodeHTTPError(err)
		}
	}

	// A global agent is listed to, readable by and runnable by every user of
	// the deployment, so publishing one is an admin decision.
	if app.Global && !isAdmin(user) {
		return nil, system.NewHTTPError403("only admins can create global agents")
	}

	// An org-scoped key acts for its organization: an agent it creates without
	// naming one belongs to that organization, not to a personal scope the key
	// cannot list or manage afterwards.
	if app.OrganizationID == "" && user.OrganizationID != "" {
		app.OrganizationID = user.OrganizationID
	}

	// If organization ID is set, authorize the user to the organization,
	// must be a member to create it
	if app.OrganizationID != "" {
		// An org that does not exist and one the caller cannot use answer the
		// same 404, as on the organization routes.
		org, err := s.lookupOrg(ctx, app.OrganizationID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, system.NewHTTPError404("organization not found")
			}
			log.Error().Err(err).Msg("failed to look up organization for new agent")
			return nil, system.NewHTTPError500("failed to look up organization")
		}
		app.OrganizationID = org.ID
		if _, err := s.authorizeOrgMember(ctx, user, app.OrganizationID); err != nil {
			if errors.Is(err, store.ErrNotFound) || errors.Is(err, orgstore.ErrKeyOrgScope) {
				return nil, system.NewHTTPError404("organization not found")
			}
			log.Error().Err(err).Msg("failed to check organization membership for new agent")
			return nil, system.NewHTTPError500("failed to check organization membership")
		}
	}

	// Getting existing tools for the user
	existingApps, err := s.Store.ListApps(ctx, &store.ListAppsQuery{
		Owner:     user.ID,
		OwnerType: user.Type,
	})
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	app.ID = system.GenerateAppID()
	app.Owner = user.ID
	app.OwnerType = user.Type
	app.Updated = time.Now()
	// A new agent has no stored avatar yet; its content type is set by the
	// upload route, never by the request body.
	app.Config.Helix.AvatarContentType = ""

	// Apply model substitutions BEFORE validation if provided
	var modelSubstitutions []ModelSubstitution
	if len(modelClasses) > 0 {
		log.Info().
			Str("user_id", user.ID).
			Str("app_name", app.Config.Helix.Name).
			Int("assistant_count_before_substitution", len(app.Config.Helix.Assistants)).
			Int("model_class_count", len(modelClasses)).
			Msg("Applying model substitutions before validation")

		substitutions, err := s.applyModelSubstitutions(ctx, user, app, modelClasses)
		if err != nil {
			log.Error().
				Err(err).
				Str("user_id", user.ID).
				Str("app_name", app.Config.Helix.Name).
				Msg("Failed to apply model substitutions, proceeding with original models")
		} else {
			modelSubstitutions = substitutions
		}

		log.Info().
			Str("user_id", user.ID).
			Str("app_name", app.Config.Helix.Name).
			Int("assistant_count_after_substitution", len(app.Config.Helix.Assistants)).
			Int("substitutions_made", len(modelSubstitutions)).
			Msg("Model substitution completed")
	} else {
		log.Info().
			Str("user_id", user.ID).
			Str("app_name", app.Config.Helix.Name).
			Int("assistant_count", len(app.Config.Helix.Assistants)).
			Msg("No model classes provided, skipping substitution")
	}

	normalizeHelixAgentAssistantSpecs(app)

	err = s.validateProvidersAndModels(ctx, user, app)
	if err != nil {
		return nil, system.NewHTTPError400(err.Error())
	}

	// Handle duplicate names by adding suffixes like (1), (2), etc.
	if app.Config.Helix.Name != "" {
		originalName := app.Config.Helix.Name
		finalName := originalName
		counter := 1

		// Keep checking until we find an available name
		for {
			nameExists := false
			for _, a := range existingApps {
				if a.Config.Helix.Name == finalName {
					nameExists = true
					break
				}
			}

			if !nameExists {
				break
			}

			// Try the next suffix
			finalName = fmt.Sprintf("%s (%d)", originalName, counter)
			counter++
		}

		// Update the app name to the final available name
		app.Config.Helix.Name = finalName

		// Also update the assistant name to match if it was the same as app name
		for i := range app.Config.Helix.Assistants {
			if app.Config.Helix.Assistants[i].Name == originalName {
				app.Config.Helix.Assistants[i].Name = finalName
			}
		}
	}

	var created *types.Agent

	err = s.validateTriggers(app.Config.Helix.Triggers)
	if err != nil {
		return nil, system.NewHTTPError400(err.Error())
	}

	app, err = store.ParseAppTools(app)
	if err != nil {
		return nil, system.NewHTTPError400(err.Error())
	}
	// Agent kind is assigned by the creation path, not by API callers.
	app.AgentKind = ""

	toolCtx := oauth.WithPersonalOAuthPolicy(ctx, user)

	// Validate and default tools
	for idx := range app.Config.Helix.Assistants {
		assistant := &app.Config.Helix.Assistants[idx]

		// Ensure we don't have tools with duplicate names
		toolNames := make(map[string]bool)
		for _, tool := range assistant.Tools {
			if toolNames[tool.Name] {
				return nil, system.NewHTTPError400(fmt.Sprintf("tool '%s' has a duplicate name", tool.Name))
			}
			toolNames[tool.Name] = true
		}

		for idx := range assistant.Tools {
			tool := assistant.Tools[idx]
			err = tools.ValidateTool(toolCtx, user.ID, assistant, tool, s.oauthManager, s.Controller.ToolsPlanner, s.mcpClientGetter, true)
			if err != nil {
				var httpErr *system.HTTPError
				if errors.As(err, &httpErr) {
					return nil, httpErr
				}
				return nil, system.NewHTTPError400(err.Error())
			}
		}
		if httpErr := s.checkNewAPIToolDestinations(ctx, assistant, nil); httpErr != nil {
			return nil, httpErr
		}

		for _, k := range assistant.Knowledge {
			err = s.validateKnowledge(k)
			if err != nil {
				return nil, system.NewHTTPError400(err.Error())
			}
		}
	}

	created, err = s.Store.CreateApp(ctx, app)
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	log.Info().Str("app_id", created.ID).Msg("Created Helix app")

	err = s.ensureKnowledge(ctx, created)
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	err = s.ensureTriggerConfigurations(ctx, created)
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	return &AgentCreateResponse{
		Agent:              created,
		ModelSubstitutions: modelSubstitutions,
	}, nil
}

// validateProvidersAndModels checks if the provider and model are valid. Provider
// can be empty, however model is required
func (s *HelixAPIServer) validateProvidersAndModels(ctx context.Context, user *types.User, app *types.Agent) error {
	for _, assistant := range app.Config.Helix.Assistants {
		if err := types.ValidateCodeAgentModelCompatibility(assistant); err != nil {
			return fmt.Errorf("assistant %q: %w", assistant.Name, err)
		}
	}

	endpoints, err := s.listEndpointsForApp(ctx, user.ID, app)
	if err != nil {
		log.Error().
			Err(err).
			Str("user_id", user.ID).
			Msg("Failed to get available providers during validation")
		return fmt.Errorf("failed to get available providers: %w", err)
	}

	// Provider references are IDs for DB-backed providers, canonical names
	// for env-baked globals, and (on legacy agents) preset names such as
	// "user/openai". Match IDs exactly and names by canonical provider kind.
	// This lets a legacy org agent be saved and migrated when the matching
	// org/global provider exists, without making a personal pe_ ID visible.
	providerKnown := func(ref string) bool {
		for _, ep := range endpoints {
			if ep.ID != "" && ep.ID == ref {
				return true
			}
			if types.CanonicalProviderName(ep.Name) == types.CanonicalProviderName(ref) {
				return true
			}
		}
		return false
	}

	log.Info().
		Str("user_id", user.ID).
		Int("available_endpoints", len(endpoints)).
		Msg("Available providers during validation")

	// Helper function to validate a provider/model pair
	validateProviderModel := func(fieldName, provider, model string, assistantName string, allowEmptyProvider bool) error {
		if provider == "" && model == "" {
			return nil // Both empty is ok
		}

		if provider == "" && !allowEmptyProvider {
			log.Error().
				Str("user_id", user.ID).
				Str("assistant_name", assistantName).
				Str("field_name", fieldName).
				Msg("Validation failed: assistant has no provider")
			return fmt.Errorf("assistant '%s' must have a provider for %s", assistantName, fieldName)
		}

		if model == "" {
			log.Error().
				Str("user_id", user.ID).
				Str("assistant_name", assistantName).
				Str("field_name", fieldName).
				Msg("Validation failed: assistant has no model")
			return fmt.Errorf("assistant '%s' must have a model for %s", assistantName, fieldName)
		}

		// If provider set, check if we have it.
		if provider != "" {
			if !providerKnown(provider) {
				log.Error().
					Str("user_id", user.ID).
					Str("assistant_name", assistantName).
					Str("field_name", fieldName).
					Str("provider", provider).
					Int("available_endpoints", len(endpoints)).
					Msg("Validation failed: provider not available")
				if app.OrganizationID != "" {
					return errors.New(types.OrganizationProviderUnavailableMessage)
				}
				return fmt.Errorf("provider '%s' is not available for %s", provider, fieldName)
			}
		}

		return nil
	}

	// Validate providers for each assistant
	for i, assistant := range app.Config.Helix.Assistants {
		log.Debug().
			Str("user_id", user.ID).
			Int("assistant_index", i).
			Str("code_agent_runtime", string(assistant.CodeAgentRuntime)).
			Str("assistant_name", assistant.Name).
			Str("provider", assistant.Provider).
			Str("model", assistant.Model).
			Str("agent_type", string(assistant.GetAgentType())).
			Msg("Validating individual assistant")

		if assistant.AgentType == types.AgentTypeHelixAgent && (assistant.Provider != "" || assistant.Model != "") {
			return fmt.Errorf("helix_agent assistant '%s' must not set top-level provider/model; use reasoning_model_provider, generation_model_provider, small_reasoning_model_provider, and small_generation_model_provider", assistant.Name)
		}

		if assistant.CodeAgentRuntime != "" && assistant.CodeAgentCredentialType == types.CodeAgentCredentialTypeAPIKey {
			// Provider and model are only required in explicit API key mode,
			// where the agent routes through the Helix proxy.
			// Subscription mode and empty credential type (legacy apps or
			// Claude Code with a direct subscription) don't need them.
			if assistant.Provider == "" {
				return fmt.Errorf("code agent runtime '%s' in api_key mode requires a provider", assistant.CodeAgentRuntime)
			}
			if assistant.Model == "" {
				return fmt.Errorf("code agent runtime '%s' in api_key mode requires a model", assistant.CodeAgentRuntime)
			}
		}

		// Validate main provider/model
		err := validateProviderModel("provider/model", assistant.Provider, assistant.Model, assistant.Name, true)
		if err != nil {
			return err
		}

		// If in agent mode, validate all agent mode model fields
		if assistant.AgentType == types.AgentTypeHelixAgent {
			// Validate reasoning model
			err := validateProviderModel("reasoning_model", assistant.ReasoningModelProvider, assistant.ReasoningModel, assistant.Name, false)
			if err != nil {
				return err
			}

			// Validate generation model
			err = validateProviderModel("generation_model", assistant.GenerationModelProvider, assistant.GenerationModel, assistant.Name, false)
			if err != nil {
				return err
			}

			// Validate small reasoning model
			err = validateProviderModel("small_reasoning_model", assistant.SmallReasoningModelProvider, assistant.SmallReasoningModel, assistant.Name, false)
			if err != nil {
				return err
			}

			// Validate small generation model
			err = validateProviderModel("small_generation_model", assistant.SmallGenerationModelProvider, assistant.SmallGenerationModel, assistant.Name, false)
			if err != nil {
				return err
			}
		}
	}

	codeAssistant := external_agent.FindZedExternalAssistant(app)
	if codeAssistant != nil && (codeAssistant.AgentType == types.AgentTypeZedExternal || codeAssistant.CodeAgentRuntime != "") {
		snapshot, err := s.discoverSelectedProviderSnapshot(ctx, app, endpoints, providerSnapshotFromEndpoints(endpoints))
		if err != nil {
			return fmt.Errorf("failed to validate selected provider model: %w", err)
		}
		if reason := external_agent.ValidateAssistantModelConfig(app, snapshot); reason != "" {
			return errors.New(reason)
		}
	}

	return nil
}

func (s *HelixAPIServer) validateKnowledge(k *types.AssistantKnowledge) error {
	return knowledge.Validate(s.Cfg, k)
}

func (s *HelixAPIServer) validateTriggers(triggers []types.Trigger) error {
	// If it's cron, check that it runs not more than once every 90 seconds
	for _, trigger := range triggers {
		if err := validateTeamsTrigger(trigger.Teams); err != nil {
			return err
		}
		if trigger.Cron != nil && trigger.Cron.Schedule != "" && trigger.Cron.Enabled {
			cronSchedule, err := cron.ParseStandard(trigger.Cron.Schedule)
			if err != nil {
				return fmt.Errorf("invalid cron schedule: %w", err)
			}

			nextRun := cronSchedule.Next(time.Now())
			secondRun := cronSchedule.Next(nextRun)
			if secondRun.Sub(nextRun) < 90*time.Second {
				return fmt.Errorf("cron trigger must not run more than once per 90 seconds")
			}
		}
	}
	return nil
}

// validateTeamsTrigger refuses to enable a Teams trigger without both Bot
// Framework credentials. The activity handler
// authenticates deliveries with the App ID; without one the Bot Framework
// SDK treats authentication as disabled, so an incomplete trigger must never
// be saved as enabled.
func validateTeamsTrigger(teams *types.TeamsTrigger) error {
	if teams == nil {
		return nil
	}
	// A disabled block may be partial: the editor saves as the operator
	// types. Only an enabled trigger has to be complete.
	if !teams.Enabled {
		return nil
	}
	if strings.TrimSpace(teams.AppID) == "" {
		return fmt.Errorf("teams trigger requires an app_id")
	}
	if teams.AppPassword == "" {
		return fmt.Errorf("teams trigger requires an app_password")
	}
	return nil
}

// ensureKnowledge creates or updates knowledge config in the database
func (s *HelixAPIServer) ensureKnowledge(ctx context.Context, app *types.Agent) error {
	var knowledge []*types.AssistantKnowledge

	// Get knowledge for all assistants
	for _, assistant := range app.Config.Helix.Assistants {
		knowledge = append(knowledge, assistant.Knowledge...)
	}

	// Used to track which knowledges are declared in the app config
	// so we can delete knowledges that are no longer specified
	foundKnowledge := make(map[string]bool)

	for _, k := range knowledge {
		var scopedPath string

		// Scope the filestore path to the app's directory if it exists
		if k.Source.Filestore != nil && (k.Source.Filestore.Path != "" || k.Source.Filestore.SeedZipURL != "") {
			// Translate simple paths like "pdfs" to "apps/:app_id/pdfs"
			ownerCtx := types.OwnerContext{
				Owner:     app.Owner,
				OwnerType: app.OwnerType,
			}

			// Use provided path or default to "files" if only zip URL is provided
			knowledgePath := k.Source.Filestore.Path
			if knowledgePath == "" && k.Source.Filestore.SeedZipURL != "" {
				knowledgePath = "files"
			}

			var err error
			scopedPath, err = s.Controller.GetFilestoreAppKnowledgePath(ownerCtx, app.ID, knowledgePath)
			if err != nil {
				return fmt.Errorf("failed to generate scoped path for knowledge '%s': %w", k.Name, err)
			}

			// Remove the global prefix from the path to store only the relative path in the database
			appPrefix := filestore.GetAppPrefix(s.Cfg.Controller.FilePrefixGlobal, app.ID)
			relativePath := strings.TrimPrefix(scopedPath, appPrefix)
			relativePath = strings.TrimPrefix(relativePath, "/")

			// Update the source path to use the scoped path
			k.Source.Filestore.Path = relativePath
		}

		existing, err := s.Store.LookupKnowledge(ctx, &store.LookupKnowledgeQuery{
			AppID: app.ID,
			Name:  k.Name,
		})

		var zipDownloadErr error
		if k.Source.Filestore != nil && k.Source.Filestore.SeedZipURL != "" {
			zipDownloadErr = s.downloadAndExtractZipToKnowledge(ctx, k.Source.Filestore.SeedZipURL, scopedPath)
		}

		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				// Determine initial state - if zip download fails, start as error state
				initialState := determineInitialState(k.Source)
				var errorMessage string

				if zipDownloadErr != nil {
					log.Error().
						Err(zipDownloadErr).
						Str("knowledge_name", k.Name).
						Str("zip_url", k.Source.Filestore.SeedZipURL).
						Msg("Failed to download and extract zip file, marking knowledge as failed")
					initialState = types.KnowledgeStateError
					errorMessage = fmt.Sprintf("Failed to download files from zip URL: %s", zipDownloadErr.Error())
				} else if k.Source.Filestore != nil && k.Source.Filestore.SeedZipURL != "" {
					// If we have a seed zip URL and it was successfully downloaded, start in pending state for indexing
					log.Info().
						Str("knowledge_name", k.Name).
						Str("zip_url", k.Source.Filestore.SeedZipURL).
						Msg("Successfully seeded knowledge from zip URL, moving to pending state for indexing")
					initialState = types.KnowledgeStatePending
				}

				// Create new knowledge
				created, err := s.Store.CreateKnowledge(ctx, &types.Knowledge{
					AppID:           app.ID,
					Name:            k.Name,
					Description:     k.Description,
					Owner:           app.Owner,
					OwnerType:       app.OwnerType,
					State:           initialState,
					Message:         errorMessage,
					RAGSettings:     k.RAGSettings,
					Source:          k.Source,
					RefreshEnabled:  k.RefreshEnabled,
					RefreshSchedule: k.RefreshSchedule,
				})
				if err != nil {
					return fmt.Errorf("failed to create knowledge '%s': %w", k.Name, err)
				}
				// OK, continue
				foundKnowledge[created.ID] = true
				continue
			}
			return fmt.Errorf("failed to create knowledge '%s': %w", k.Name, err)
		}

		// Update existing knowledge
		existing.Description = k.Description
		existing.RAGSettings = k.RAGSettings
		existing.Source = k.Source
		existing.RefreshEnabled = k.RefreshEnabled
		existing.RefreshSchedule = k.RefreshSchedule

		// If this is an existing knowledge with a seed zip URL, check if we need to re-download and move to pending
		if existing.Source.Filestore != nil && existing.Source.Filestore.SeedZipURL != "" {
			if zipDownloadErr != nil {
				log.Error().
					Err(zipDownloadErr).
					Str("knowledge_name", existing.Name).
					Str("zip_url", existing.Source.Filestore.SeedZipURL).
					Msg("Failed to download and extract zip file for existing knowledge, marking as error")
				existing.State = types.KnowledgeStateError
				existing.Message = fmt.Sprintf("Failed to download files from zip URL: %s", zipDownloadErr.Error())
			} else if existing.State == types.KnowledgeStatePreparing || existing.State == types.KnowledgeStateError {
				// If existing knowledge was in preparing or error state and zip download succeeded, move to pending
				log.Info().
					Str("knowledge_name", existing.Name).
					Str("zip_url", existing.Source.Filestore.SeedZipURL).
					Msg("Successfully seeded existing knowledge from zip URL, moving to pending state for indexing")
				existing.State = types.KnowledgeStatePending
				existing.Message = ""
			}
		}

		_, err = s.Store.UpdateKnowledge(ctx, existing)
		if err != nil {
			return fmt.Errorf("failed to update knowledge '%s': %w", existing.Name, err)
		}

		foundKnowledge[existing.ID] = true
	}

	existingKnowledge, err := s.Store.ListKnowledge(ctx, &store.ListKnowledgeQuery{
		AppID: app.ID,
	})
	if err != nil {
		return fmt.Errorf("failed to list knowledge for app '%s': %w", app.ID, err)
	}

	for _, k := range existingKnowledge {
		if !foundKnowledge[k.ID] {
			// Delete knowledge that is no longer specified in the app config
			err = s.deleteKnowledgeAndVersions(k)
			if err != nil {
				return fmt.Errorf("failed to delete knowledge '%s': %w", k.Name, err)
			}
		}
	}

	return nil
}

// ensureTriggerConfigurations ensures that the trigger configurations for the app are created in the database
func (s *HelixAPIServer) ensureTriggerConfigurations(ctx context.Context, app *types.Agent) error {
	// Check if we already have a trigger configuration for this app
	existingTriggers, err := s.Store.ListTriggerConfigurations(ctx, &store.ListTriggerConfigurationsQuery{
		AppID: app.ID,
	})
	if err != nil {
		return fmt.Errorf("failed to list trigger configurations for app '%s': %w", app.ID, err)
	}

	for _, trigger := range app.Config.Helix.Triggers {
		if trigger.AzureDevOps != nil && trigger.AzureDevOps.Enabled {
			err := s.ensureAzureDevOpsTrigger(ctx, existingTriggers, app, trigger)
			if err != nil {
				return fmt.Errorf("failed to ensure azure devops trigger: %w", err)
			}
		}
	}

	// All done
	return nil
}

func (s *HelixAPIServer) ensureAzureDevOpsTrigger(ctx context.Context, existingTriggers []*types.TriggerConfiguration, app *types.Agent, trigger types.Trigger) error {
	// Check if we already have this config
	for _, t := range existingTriggers {
		if t.Trigger.AzureDevOps != nil && t.Trigger.AzureDevOps.Enabled {
			// We already have this config
			return nil
		}
	}

	if _, err := ensureWebhookTriggerSecret(&trigger, nil); err != nil {
		return err
	}

	// Create a new trigger configuration
	triggerConfig := &types.TriggerConfiguration{
		AppID:          app.ID,
		Trigger:        trigger,
		Owner:          app.Owner,
		OwnerType:      app.OwnerType,
		OrganizationID: app.OrganizationID,
		Name:           "Azure DevOps",
	}

	_, err := s.Store.CreateTriggerConfiguration(ctx, triggerConfig)
	if err != nil {
		return fmt.Errorf("failed to create azure devops trigger: %w", err)
	}

	// All done
	return nil
}

// determineInitialState decides whether a new knowledge source should start in the 'preparing' or 'pending' state
// Only file-based knowledge sources should start in 'preparing' state, all others should start in 'pending'
func determineInitialState(source types.KnowledgeSource) types.KnowledgeState {
	// If the source is file-based, it requires user to upload files first
	if source.Filestore != nil {
		return types.KnowledgeStatePreparing
	}
	// For all other sources (web, S3, GCS, direct content), start in pending state
	return types.KnowledgeStatePending
}

// getAgent godoc
// @Summary Get agent by ID
// @Description Get agent by ID.
// @Tags    agents

// @Success 200 {object} types.Agent
// @Param id path string true "Agent ID"
// @Router /api/v1/agents/{id} [get]
// @Security BearerAuth
func (s *HelixAPIServer) getAgent(_ http.ResponseWriter, r *http.Request) (*types.Agent, *system.HTTPError) {
	app, herr := s.loadReadableAgent(r)
	if herr != nil {
		return nil, herr
	}
	s.redactAppForUser(r.Context(), getRequestUser(r), app)
	return app, nil
}

// loadReadableAgent loads the agent named in the request and checks the
// caller may read it. The result still holds its credentials: callers that
// write it to a response must redact it first.
func (s *HelixAPIServer) loadReadableAgent(r *http.Request) (*types.Agent, *system.HTTPError) {
	user := getRequestUser(r)
	id := getID(r)

	app, err := s.Store.GetApp(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, system.NewHTTPError404(store.ErrNotFound.Error())
		}
		return nil, system.NewHTTPError500(err.Error())
	}

	err = s.authorizeUserToApp(r.Context(), user, app, types.ActionGet)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}
	return app, nil
}

// appSystemPrompt reads the first assistant's system prompt, guarding
// against an empty Assistants slice on either side of a diff.
func appSystemPrompt(app *types.App) string {
	if app == nil || len(app.Config.Helix.Assistants) == 0 {
		return ""
	}
	return app.Config.Helix.Assistants[0].SystemPrompt
}

// appAgentRuntimeConfig is the part of an App's assistant that a running
// helix-org sandbox bakes in at process start: the ACP agent binary is spawned
// with the model, provider and reasoning effort in its environment (see the
// opencode agent_servers config the settings daemon writes), so none of these
// reach a live agent until it is restarted. Compared before and after a save
// to decide whether to arm the restart-required banner.
type agentRuntimeConfig struct {
	systemPrompt            string
	codeAgentRuntime        types.CodeAgentRuntime
	codeAgentCredentialType types.CodeAgentCredentialType
	provider                string
	model                   string
	reasoningEffort         string
	generationModelProvider string
	generationModel         string
	claudeSubscriptionModel string
}

func appAgentRuntimeConfig(app *types.App) agentRuntimeConfig {
	if app == nil || len(app.Config.Helix.Assistants) == 0 {
		return agentRuntimeConfig{}
	}
	a := app.Config.Helix.Assistants[0]
	return agentRuntimeConfig{
		systemPrompt:            a.SystemPrompt,
		codeAgentRuntime:        a.CodeAgentRuntime,
		codeAgentCredentialType: a.CodeAgentCredentialType,
		provider:                a.Provider,
		model:                   a.Model,
		reasoningEffort:         a.ReasoningEffort,
		generationModelProvider: a.GenerationModelProvider,
		generationModel:         a.GenerationModel,
		claudeSubscriptionModel: a.ClaudeSubscriptionModel,
	}
}

// updateAgent godoc
// @Summary Update an existing agent
// @Description Update existing agent
// @Tags    agents

// @Success 200 {object} types.Agent
// @Param request    body types.Agent true "Request body with agent configuration.")
// @Param id path string true "Tool ID"
// @Router /api/v1/agents/{id} [put]
// @Security BearerAuth
func (s *HelixAPIServer) updateAgent(_ http.ResponseWriter, r *http.Request) (*types.Agent, *system.HTTPError) {
	user := getRequestUser(r)

	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, system.NewHTTPError400(fmt.Sprintf("failed to read request body, error: %s", err))
	}
	var update types.Agent
	if err := json.Unmarshal(body, &update); err != nil {
		return nil, jsonDecodeHTTPError(err)
	}
	// An update that omits "global" keeps the stored value; only an explicit
	// value is a request to change it.
	var fields struct {
		Global *bool `json:"global"`
	}
	_ = json.Unmarshal(body, &fields)

	id := getID(r)
	if update.ID != "" && update.ID != id {
		return nil, system.NewHTTPError400("app ID in request body does not match URL")
	}
	update.ID = id

	// Getting existing app
	existing, err := s.Store.GetApp(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, system.NewHTTPError404(store.ErrNotFound.Error())
		}
		return nil, system.NewHTTPError500(err.Error())
	}

	if existing == nil {
		return nil, system.NewHTTPError404(store.ErrNotFound.Error())
	}

	// Some fields are not allowed to be changed
	update.OrganizationID = existing.OrganizationID
	update.Owner = existing.Owner
	update.OwnerType = existing.OwnerType
	update.Created = existing.Created
	update.AgentKind = existing.AgentKind
	// The avatar's content type is derived by the upload route from the
	// bytes it stored; the config API cannot relabel it.
	update.Config.Helix.AvatarContentType = existing.Config.Helix.AvatarContentType

	err = s.authorizeUserToApp(r.Context(), user, existing, types.ActionUpdate)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	// A client that round-trips a redacted agent sends masked placeholders
	// back: they mean "keep the stored credential".
	restoreMaskedAgentSecrets(existing.Config, &update.Config)

	if fields.Global == nil {
		update.Global = existing.Global
	}
	if update.Global != existing.Global && !isAdmin(user) {
		return nil, system.NewHTTPError403("only admins can change whether an agent is global")
	}

	if s.helixOrg != nil && s.helixOrg.store != nil && existing.OrganizationID != "" {
		bots, listErr := s.helixOrg.store.Nodes.List(r.Context(), existing.OrganizationID)
		if listErr != nil {
			return nil, system.NewHTTPError500(listErr.Error())
		}
		for _, bot := range bots {
			if bot.AgentID == existing.ID {
				if len(update.Config.Helix.Assistants) != 1 {
					return nil, system.NewHTTPError400("org-linked agent must contain exactly one assistant")
				}
				update.Config.Helix.Assistants[0].Name = update.Config.Helix.Name
			}
		}
	}

	normalizeHelixAgentAssistantSpecs(&update)

	err = s.validateProvidersAndModels(r.Context(), user, &update)
	if err != nil {
		return nil, system.NewHTTPError400(err.Error())
	}

	err = s.validateTriggers(update.Config.Helix.Triggers)
	if err != nil {
		return nil, system.NewHTTPError400(err.Error())
	}

	updatedWithTools, err := store.ParseAppTools(&update)
	if err != nil {
		return nil, system.NewHTTPError400(err.Error())
	}

	updatedWithTools.Updated = time.Now()

	toolCtx := oauth.WithPersonalOAuthPolicy(r.Context(), user)

	// Validate and default tools
	for idx := range updatedWithTools.Config.Helix.Assistants {
		assistant := &updatedWithTools.Config.Helix.Assistants[idx]

		// Ensure we don't have tools with duplicate names
		toolNames := make(map[string]bool)
		for _, tool := range assistant.Tools {
			if toolNames[tool.Name] {
				return nil, system.NewHTTPError400(fmt.Sprintf("tool '%s' has a duplicate name", tool.Name))
			}
			toolNames[tool.Name] = true
		}

		for idx := range assistant.Tools {
			tool := assistant.Tools[idx]
			err = tools.ValidateTool(toolCtx, user.ID, assistant, tool, s.oauthManager, s.Controller.ToolsPlanner, s.mcpClientGetter, true)
			if err != nil {
				var httpErr *system.HTTPError
				if errors.As(err, &httpErr) {
					return nil, httpErr
				}
				return nil, system.NewHTTPError400(err.Error())
			}
		}
		if httpErr := s.checkNewAPIToolDestinations(r.Context(), assistant, existing); httpErr != nil {
			return nil, httpErr
		}

		for _, k := range assistant.Knowledge {
			err = s.validateKnowledge(k)
			if err != nil {
				return nil, system.NewHTTPError400(err.Error())
			}
		}
	}

	// Updating the app
	updated, err := s.Store.UpdateApp(r.Context(), updatedWithTools)
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	// A changed system prompt, model, provider, runtime or effort is
	// restart-sensitive for any helix-org Bot backed by this App: the running
	// sandbox materialized AGENTS.md/CLAUDE.md from the old prompt and spawned
	// its agent process with the old model in its environment.
	// s.orgAgentConfigChanged is nil when helix-org isn't mounted, and a no-op
	// save must not fire it.
	if s.orgAgentConfigChanged != nil && appAgentRuntimeConfig(existing) != appAgentRuntimeConfig(updated) {
		s.orgAgentConfigChanged(r.Context(), updated.ID)
	}

	restore := func(updateErr error) *system.HTTPError {
		rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
		defer cancel()
		if _, rollbackErr := s.Store.UpdateApp(rollbackCtx, existing); rollbackErr != nil {
			return system.NewHTTPError500(fmt.Sprintf("%v; restore agent app: %v", updateErr, rollbackErr))
		}
		return system.NewHTTPError500(updateErr.Error())
	}

	err = s.ensureKnowledge(r.Context(), updated)
	if err != nil {
		return nil, restore(err)
	}

	err = s.ensureTriggerConfigurations(r.Context(), updated)
	if err != nil {
		return nil, restore(err)
	}
	if err := s.syncOrgAgentProjectCodeAgentConfig(r.Context(), updated); err != nil {
		return nil, restore(err)
	}
	return updated, nil
}

func (s *HelixAPIServer) syncOrgAgentProjectCodeAgentConfig(ctx context.Context, app *types.App) error {
	if app.AgentKind != types.AgentKindOrg || app.OrganizationID == "" {
		return nil
	}
	var linkedNode *orgchart.Node
	if s.helixOrg != nil && s.helixOrg.store != nil && s.helixOrg.store.Nodes != nil {
		nodes, err := s.helixOrg.store.Nodes.List(ctx, app.OrganizationID)
		if err != nil {
			return fmt.Errorf("list linked Org Bots: %w", err)
		}
		for i := range nodes {
			if nodes[i].AgentID != app.ID {
				continue
			}
			if linkedNode != nil {
				return fmt.Errorf("legacy App %s is linked to more than one Org Bot", app.ID)
			}
			linkedNode = &nodes[i]
		}
	}
	projects, err := s.Store.ListProjects(ctx, &store.ListProjectsQuery{OrganizationID: app.OrganizationID})
	if err != nil {
		return fmt.Errorf("list linked projects: %w", err)
	}
	var linked *types.Project
	for _, project := range projects {
		if project == nil || project.OrganizationID != app.OrganizationID || project.DefaultHelixAppID != app.ID {
			continue
		}
		if linked != nil {
			return fmt.Errorf("Org Bot %s is linked to more than one project", app.ID)
		}
		linked = project
	}
	if linked == nil && linkedNode == nil {
		return nil
	}
	desired, err := external_agent.MaterializeCodeAgentConfig(app, nil)
	if err != nil {
		return fmt.Errorf("materialize Org Bot execution config: %w", err)
	}
	var previousProjectConfig *types.CodeAgentExecutionConfig
	if linked != nil {
		previousProjectConfig = linked.CodeAgentConfig
		projectConfig := *desired
		if previousProjectConfig != nil {
			projectConfig.ServiceTier = previousProjectConfig.ServiceTier
		}
		linked.CodeAgentConfig = &projectConfig
		if err := s.Store.UpdateProject(ctx, linked); err != nil {
			return fmt.Errorf("sync linked project %s: %w", linked.ID, err)
		}
	}
	if linkedNode != nil {
		nodeConfig := *desired
		if linkedNode.CodeAgentConfig != nil {
			nodeConfig.ServiceTier = linkedNode.CodeAgentConfig.ServiceTier
		}
		if reflect.DeepEqual(linkedNode.CodeAgentConfig, &nodeConfig) {
			return nil
		}
		if err := s.helixOrg.store.Nodes.UpdateCodeAgentConfig(ctx, app.OrganizationID, linkedNode.ID, &nodeConfig, time.Now().UTC()); err != nil {
			if linked != nil {
				linked.CodeAgentConfig = previousProjectConfig
				if rollbackErr := s.Store.UpdateProject(context.WithoutCancel(ctx), linked); rollbackErr != nil {
					return fmt.Errorf("sync Org Bot %s: %v; restore linked project %s: %w", linkedNode.ID, err, linked.ID, rollbackErr)
				}
			}
			return fmt.Errorf("sync Org Bot %s: %w", linkedNode.ID, err)
		}
	}
	return nil
}

// deleteAgent godoc
// @Summary Delete agent
// @Description Delete agent.
// @Tags    agents

// @Success 200
// @Param id path string true "Agent ID"
// @Router /api/v1/agents/{id} [delete]
// @Security BearerAuth
func (s *HelixAPIServer) deleteAgent(_ http.ResponseWriter, r *http.Request) (*types.Agent, *system.HTTPError) {
	user := getRequestUser(r)
	id := getID(r)

	// Users need to specify if they want to keep the knowledge, by default - deleting
	keepKnowledge := r.URL.Query().Get("keep_knowledge") == "true"

	existing, err := s.Store.GetApp(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, system.NewHTTPError404(store.ErrNotFound.Error())
		}
		return nil, system.NewHTTPError500(err.Error())
	}

	err = s.authorizeUserToApp(r.Context(), user, existing, types.ActionDelete)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}
	if s.helixOrg != nil && s.helixOrg.store != nil && s.helixOrg.lifecycle != nil && existing.OrganizationID != "" {
		bots, listErr := s.helixOrg.store.Nodes.List(r.Context(), existing.OrganizationID)
		if listErr != nil {
			return nil, system.NewHTTPError500(listErr.Error())
		}
		for _, bot := range bots {
			linked := bot.AgentID == id
			if !linked && bot.AgentID == "" {
				state, stateErr := runtimehelix.LoadState(r.Context(), s.helixOrg.store, existing.OrganizationID, bot.ID)
				if stateErr != nil && !errors.Is(stateErr, orgdomainstore.ErrNotFound) {
					return nil, system.NewHTTPError500(stateErr.Error())
				}
				linked = stateErr == nil && state.AgentID == id
			}
			if linked {
				if keepKnowledge {
					return nil, system.NewHTTPError400("keep_knowledge is not supported when deleting an org-linked agent")
				}
				if deleteErr := s.helixOrg.lifecycle.Delete(r.Context(), existing.OrganizationID, bot.ID, lifecycle.Actor{Type: orgaudit.ActorUser, ID: user.ID}); deleteErr != nil {
					if errors.Is(deleteErr, lifecycle.ErrDeleteInProgress) {
						return nil, system.NewHTTPError409(deleteErr.Error())
					}
					return nil, system.NewHTTPError500(deleteErr.Error())
				}
				return existing, nil
			}
		}
	}
	if err := s.deleteAppData(r.Context(), id, keepKnowledge); err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}
	return existing, nil
}

func (s *HelixAPIServer) deleteAppData(ctx context.Context, id string, keepKnowledge bool) error {
	if !keepKnowledge {
		knowledge, err := s.Store.ListKnowledge(ctx, &store.ListKnowledgeQuery{
			AppID: id,
		})
		if err != nil {
			return err
		}

		for _, k := range knowledge {
			err = s.Store.DeleteKnowledge(ctx, k.ID)
			if err != nil {
				return err
			}
		}
	}

	return s.Store.DeleteApp(ctx, id)
}

// getAppOAuthTokenEnv retrieves OAuth tokens for the app
func (s *HelixAPIServer) getAppOAuthTokenEnv(ctx context.Context, user *types.User, appRecord *types.Agent) map[string]string {
	oauthTokens := make(map[string]string)

	// Personal OAuth connections belong to the human account and must not be
	// resolved when the caller authenticated with a scoped credential.
	if !oauth.CanUsePersonalConnections(user) {
		log.Warn().
			Str("app_id", appRecord.ID).
			Msg("Refusing personal OAuth token resolution for scoped credential")
		return oauthTokens
	}

	// Skip if OAuth manager is not available
	if s.oauthManager == nil {
		log.Debug().Msg("OAuth manager is not available, skipping token retrieval")
		return oauthTokens
	}

	oauthCtx := oauth.WithPersonalOAuthPolicy(ctx, user)

	log.Info().
		Str("app_id", appRecord.ID).
		Str("user_id", user.ID).
		Msg("Getting OAuth tokens for app")

	// DEBUG: Print available OAuth providers for diagnostics
	providers, err := s.Store.ListOAuthProviders(ctx, &store.ListOAuthProvidersQuery{
		Enabled: true,
	})
	if err != nil {
		log.Error().Err(err).Msg("Failed to list available OAuth providers")
	} else {
		providerStrings := make([]string, 0, len(providers))
		for _, p := range providers {
			providerStrings = append(providerStrings, p.Name)
		}
		log.Info().
			Strs("available_providers", providerStrings).
			Str("user_id", user.ID).
			Msg("Available OAuth providers for user")
	}

	// First check each tool for OAuth provider requirements
	for idx, assistant := range appRecord.Config.Helix.Assistants {
		log.Debug().
			Int("assistant_index", idx).
			Str("assistant_name", assistant.Name).
			Int("tool_count", len(assistant.Tools)).
			Msg("Checking assistant for OAuth tools")

		// Check each tool for OAuth requirements
		for tIdx, tool := range assistant.Tools {
			log.Debug().
				Int("tool_index", tIdx).
				Str("tool_name", tool.Name).
				Str("tool_type", string(tool.ToolType)).
				Interface("tool_config", tool.Config).
				Msg("Checking tool for OAuth requirements")

			if tool.ToolType == types.ToolTypeAPI && tool.Config.API != nil {
				log.Debug().
					Str("tool_name", tool.Name).
					Str("oauth_provider", tool.Config.API.OAuthProvider).
					Strs("oauth_scopes", tool.Config.API.OAuthScopes).
					Msg("Tool API configuration")

				if tool.Config.API.OAuthProvider != "" {
					providerName := tool.Config.API.OAuthProvider
					requiredScopes := tool.Config.API.OAuthScopes

					log.Debug().
						Str("provider", providerName).
						Strs("scopes", requiredScopes).
						Msg("Checking OAuth token for tool")

					// DEBUG: Check if user has connections for this provider
					connections, connErr := s.Store.ListOAuthConnections(ctx, &store.ListOAuthConnectionsQuery{
						UserID:     user.ID,
						ProviderID: "", // We'll do filtering manually
					})
					if connErr != nil {
						log.Error().
							Err(connErr).
							Str("provider", providerName).
							Str("user_id", user.ID).
							Msg("Failed to list user connections for provider")
					} else {
						// Filter connections for this provider
						var matchingConnections []*types.OAuthConnection
						var matchingProvider *types.OAuthProvider
						for _, p := range providers {
							if p.Name == providerName {
								matchingProvider = p
								break
							}
						}

						if matchingProvider != nil {
							for _, conn := range connections {
								if conn.ProviderID == matchingProvider.ID {
									matchingConnections = append(matchingConnections, conn)
								}
							}

							log.Info().
								Str("provider", providerName).
								Str("provider_id", matchingProvider.ID).
								Str("user_id", user.ID).
								Int("connection_count", len(matchingConnections)).
								Msg("Found OAuth connections for provider")
						}
					}

					token, err := s.oauthManager.GetTokenForTool(oauthCtx, user.ID, providerName, requiredScopes)
					if err == nil && token != "" {
						// Add the token directly to the map
						oauthTokens[providerName] = token
						log.Info().
							Str("provider", providerName).
							Str("provider_key", providerName).
							Int("token_length", len(token)).
							Msg("Added OAuth token to app environment")
					} else {
						var scopeErr *oauth.ScopeError
						if errors.As(err, &scopeErr) {
							log.Warn().
								Str("app_id", appRecord.ID).
								Str("user_id", user.ID).
								Str("provider", providerName).
								Strs("missing_scopes", scopeErr.Missing).
								Strs("required_scopes", requiredScopes).
								Msg("Missing required OAuth scopes for tool")
						} else {
							log.Warn().
								Err(err).
								Str("provider", providerName).
								Str("error_type", fmt.Sprintf("%T", err)).
								Msg("Failed to get OAuth token for tool")
						}
					}
				}
			}
		}
	}

	// Log if no OAuth tokens were found
	if len(oauthTokens) > 0 {
		log.Info().
			Str("app_id", appRecord.ID).
			Str("user_id", user.ID).
			Int("token_count", len(oauthTokens)).
			Interface("provider_keys", maps.Keys(oauthTokens)).
			Msg("Retrieved OAuth tokens for app")
	}

	return oauthTokens
}

// appRunAPIAction godoc
// @Summary Run an API action
// @Description Runs an API action for an agent
// @Accept json
// @Produce json
// @Param request body types.RunAPIActionRequest true "Request"
// @Router /api/v1/agents/{id}/api-actions [post]
// @Success 200 {object} types.RunAPIActionResponse
// @Failure 400 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security BearerAuth
func (s *HelixAPIServer) appRunAPIAction(_ http.ResponseWriter, r *http.Request) (*types.RunAPIActionResponse, *system.HTTPError) {
	user := getRequestUser(r)
	id := getID(r)

	app, err := s.Store.GetAppWithTools(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, system.NewHTTPError404("app not found")
		}
		return nil, system.NewHTTPError500(err.Error())
	}

	if err := s.authorizeUserToApp(r.Context(), user, app, types.ActionUseAction); err != nil {
		return nil, system.NewHTTPError403("you do not have permission to run this action")
	}

	// load the body of the request
	var req types.RunAPIActionRequest
	err = json.NewDecoder(r.Body).Decode(&req)
	if err != nil {
		return nil, jsonDecodeHTTPError(err)
	}

	if req.Action == "" {
		return nil, system.NewHTTPError400("action is required")
	}

	if len(app.Config.Helix.Assistants) == 0 {
		return nil, system.NewHTTPError400("action is required")
	}

	// Validate whether action is valid
	tool, ok := tools.GetToolFromAction(app.Config.Helix.Assistants[0].Tools, req.Action)
	if !ok {
		return nil, system.NewHTTPError400(fmt.Sprintf("action %s not found in the assistant tools", req.Action))
	}

	req.Tool = tool

	if tool.Config.API != nil && tool.Config.API.OAuthProvider != "" && !oauth.CanUsePersonalConnections(user) {
		return nil, system.NewHTTPError403("scoped API keys cannot run API actions that use personal OAuth connections")
	}

	log.Info().
		Str("app_id", id).
		Str("user_id", user.ID).
		Str("action", req.Action).
		Str("tool", tool.Name).
		Msg("Running API action")

	// Get OAuth tokens directly as a map
	oauthCtx := oauth.WithPersonalOAuthPolicy(r.Context(), user)
	req.OAuthTokens = s.getAppOAuthTokenEnv(oauthCtx, user, app)

	log.Info().
		Str("app_id", id).
		Str("user_id", user.ID).
		Str("action", req.Action).
		Int("oauth_token_count", len(req.OAuthTokens)).
		Interface("oauth_providers", maps.Keys(req.OAuthTokens)).
		Msg("API action with OAuth tokens")

	response, err := s.Controller.ToolsPlanner.RunAPIActionWithParameters(oauthCtx, &req)
	if err != nil {
		log.Error().
			Err(err).
			Str("app_id", id).
			Str("action", req.Action).
			Msg("Failed to run API action")
		if errors.Is(err, oauth.ErrPersonalOAuthNotAllowed) {
			return nil, system.NewHTTPError403(err.Error())
		}
		if errors.Is(err, netguard.ErrBlockedDestination) {
			return nil, system.NewHTTPError400("the API action's URL is not an allowed destination: loopback, private-network, link-local and reserved addresses are blocked")
		}
		return nil, system.NewHTTPError500(err.Error())
	}

	log.Info().
		Str("app_id", id).
		Str("action", req.Action).
		Msg("API action completed successfully")

	return response, nil
}

// getAppUsage godoc
// @Summary Get agent usage
// @Description Get agent daily usage
// @Accept json
// @Produce json
// @Tags    agents
// @Param   id path string true "Agent ID"
// @Param   from query string false "Start date"
// @Param   to query string false "End date"
// @Success 200 {array} types.AggregatedUsageMetric
// @Failure 400 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Router /api/v1/agents/{id}/daily-usage [get]
// @Security BearerAuth
func (s *HelixAPIServer) getAppDailyUsage(_ http.ResponseWriter, r *http.Request) ([]*types.AggregatedUsageMetric, *system.HTTPError) {
	user := getRequestUser(r)
	id := getID(r)

	from := time.Now().Add(-time.Hour * 24 * 7) // Last 7 days
	to := time.Now()

	var err error

	if r.URL.Query().Get("from") != "" {
		from, err = time.Parse(time.DateOnly, r.URL.Query().Get("from"))
		if err != nil {
			return nil, system.NewHTTPError400(fmt.Sprintf("failed to parse from date: %s", err))
		}
	}

	if r.URL.Query().Get("to") != "" {
		to, err = time.Parse(time.DateOnly, r.URL.Query().Get("to"))
		if err != nil {
			return nil, system.NewHTTPError400(fmt.Sprintf("failed to parse to date: %s", err))
		}
	}

	app, err := s.Store.GetApp(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, system.NewHTTPError404(store.ErrNotFound.Error())
		}
		return nil, system.NewHTTPError500(err.Error())
	}

	err = s.authorizeUserToApp(r.Context(), user, app, types.ActionGet)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	metrics, err := s.Store.GetAppDailyUsageMetrics(r.Context(), id, from, to)
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}
	return metrics, nil
}

// getAppUsersDailyUsage godoc
// @Summary Get agent users daily usage
// @Description Get agent users daily usage
// @Accept json
// @Produce json
// @Tags    agents
// @Param   id path string true "Agent ID"
// @Param   from query string false "Start date"
// @Param   to query string false "End date"
// @Success 200 {array} types.AggregatedUsageMetric
// @Failure 400 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Router /api/v1/agents/{id}/users-daily-usage [get]
// @Security BearerAuth
func (s *HelixAPIServer) getAppUsersDailyUsage(_ http.ResponseWriter, r *http.Request) ([]*types.UsersAggregatedUsageMetric, *system.HTTPError) {
	user := getRequestUser(r)
	id := getID(r)

	from := time.Now().Add(-time.Hour * 24 * 7) // Last 7 days
	to := time.Now()

	var err error

	if r.URL.Query().Get("from") != "" {
		from, err = time.Parse(time.DateOnly, r.URL.Query().Get("from"))
		if err != nil {
			return nil, system.NewHTTPError400(fmt.Sprintf("failed to parse from date: %s", err))
		}
	}

	if r.URL.Query().Get("to") != "" {
		to, err = time.Parse(time.DateOnly, r.URL.Query().Get("to"))
		if err != nil {
			return nil, system.NewHTTPError400(fmt.Sprintf("failed to parse to date: %s", err))
		}
	}

	app, err := s.Store.GetApp(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, system.NewHTTPError404(store.ErrNotFound.Error())
		}
		return nil, system.NewHTTPError500(err.Error())
	}

	// Per-user usage is other users' activity, so it needs management access
	// to the app, not just the read access every user has to a global app.
	err = s.authorizeUserToApp(r.Context(), user, app, types.ActionUpdate)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	metrics, err := s.Store.GetAppUsersAggregatedUsageMetrics(r.Context(), id, from, to)
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	// TODO: get pricing info for days

	return redactUsageUsers(metrics), nil
}

// getAppUserAccess godoc
// @Summary Get current user's access level for an agent
// @Description Returns the access rights the current user has for this agent
// @Tags    agents
// @Success 200 {object} types.UserAppAccessResponse
// @Param id path string true "Agent ID"
// @Router /api/v1/agents/{id}/user-access [get]
// @Security BearerAuth
func (s *HelixAPIServer) getAppUserAccess(_ http.ResponseWriter, r *http.Request) (*types.UserAppAccessResponse, *system.HTTPError) {
	// Get current user and app ID
	user := getRequestUser(r)
	id := getID(r)

	// Get the app
	app, err := s.Store.GetApp(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, system.NewHTTPError404(store.ErrNotFound.Error())
		}
		return nil, system.NewHTTPError500(err.Error())
	}

	// Initialize response with no permissions
	response := &types.UserAppAccessResponse{
		CanRead:  false,
		CanWrite: false,
		IsAdmin:  false,
	}

	// Check if user is the owner or an admin
	if app.Owner == user.ID || isAdmin(user) {
		// Owner or admin has full access
		response.CanRead = true
		response.CanWrite = true
		response.IsAdmin = true
		return response, nil
	}

	// If the app is global, anyone can read it
	if app.Global {
		response.CanRead = true
		return response, nil
	}

	if app.OrganizationID == "" {
		return response, nil
	}

	// For organization apps, check access grants

	// Check if user is in the organization
	orgMembership, err := s.Store.GetOrganizationMembership(r.Context(), &store.GetOrganizationMembershipQuery{
		OrganizationID: app.OrganizationID,
		UserID:         user.ID,
	})
	if err != nil {
		// Always return the response, even if the user has no access
		// This way the frontend can know the user's permission level
		return response, nil
	}

	// If user is organization owner, they have admin access
	if orgMembership.Role == types.OrganizationRoleOwner {
		response.CanRead = true
		response.CanWrite = true
		response.IsAdmin = true
		return response, nil
	}

	// Check app-level access (includes project-based fallback)
	readErr := s.authorizeUserToApp(r.Context(), user, app, types.ActionGet)
	writeErr := s.authorizeUserToApp(r.Context(), user, app, types.ActionUpdate)

	if readErr == nil {
		response.CanRead = true
	}
	if writeErr == nil {
		response.CanWrite = true
	}

	// Always return the response, even if the user has no access
	// This way the frontend can know the user's permission level
	return response, nil
}

// uploadAppAvatar godoc
// @Summary Upload agent avatar
// @Description Upload a base64 encoded image as the agent's avatar
// @Tags    agents
// @Accept  text/plain
// @Produce json
// @Param id path string true "Agent ID"
// @Param image body string true "Base64 encoded image data"
// @Success 200
// @Failure 400 {object} system.HTTPError
// @Failure 403 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Router /api/v1/agents/{id}/avatar [post]
// @Security BearerAuth
func (s *HelixAPIServer) uploadAppAvatar(rw http.ResponseWriter, r *http.Request) {
	user := getRequestUser(r)
	id := getID(r)

	// Get the app to check permissions
	app, err := s.Store.GetApp(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.Error(rw, "app not found", http.StatusNotFound)
			return
		}
		http.Error(rw, err.Error(), http.StatusInternalServerError)
		return
	}

	// Check if user has permission to update the app
	err = s.authorizeUserToApp(r.Context(), user, app, types.ActionUpdate)
	if err != nil {
		http.Error(rw, "unauthorized", http.StatusForbidden)
		return
	}

	// Setup limit reader for 3MB
	limitReader := io.LimitReader(r.Body, 3*1024*1024)

	// Read the request body
	body, err := io.ReadAll(limitReader)
	if err != nil {
		http.Error(rw, "failed to read request body", http.StatusBadRequest)
		return
	}

	// Decode base64 image
	decoded, err := base64.StdEncoding.DecodeString(string(body))
	if err != nil {
		http.Error(rw, "invalid base64 image data", http.StatusBadRequest)
		return
	}

	// Validate image format
	contentType := http.DetectContentType(decoded)

	// Check if it's an SVG file by looking at the content
	isSVG := strings.Contains(string(decoded), "<svg") && strings.Contains(string(decoded), "</svg>")

	if !strings.HasPrefix(contentType, "image/") && !isSVG {
		http.Error(rw, fmt.Sprintf("invalid image format: %s", contentType), http.StatusBadRequest)
		return
	}

	// For SVG files, ensure we set the correct content type
	if isSVG {
		contentType = "image/svg+xml"
	}

	// Write to avatars bucket using just the app ID as the key
	key := getAvatarKey(id)
	err = s.avatarsBucket.WriteAll(r.Context(), key, decoded, nil)
	if err != nil {
		http.Error(rw, fmt.Sprintf("failed to save avatar: %s", err), http.StatusInternalServerError)
		return
	}

	// Update app config with avatar URL and content type
	app.Config.Helix.Avatar = fmt.Sprintf("/api/v1/agents/%s/avatar", id)
	app.Config.Helix.AvatarContentType = contentType
	_, err = s.Store.UpdateApp(r.Context(), app)
	if err != nil {
		http.Error(rw, "failed to update app", http.StatusInternalServerError)
		return
	}

	rw.WriteHeader(http.StatusOK)
}

// getAppTriggerStatus godoc
// @Summary Get agent trigger status
// @Description Get the status of a specific trigger type for an agent
// @Tags    agents
// @Success 200 {object} types.TriggerStatus
// @Param id path string true "Agent ID"
// @Param trigger_type query string true "Trigger type (e.g., slack)"
// @Router /api/v1/agents/{id}/trigger-status [get]
// @Security BearerAuth
func (s *HelixAPIServer) getAppTriggerStatus(rw http.ResponseWriter, r *http.Request) {
	user := getRequestUser(r)
	id := getID(r)

	triggerType := r.URL.Query().Get("trigger_type")
	if triggerType == "" {
		writeErrResponse(rw, errors.New("trigger_type is required"), http.StatusBadRequest)
		return
	}

	app, err := s.Store.GetApp(r.Context(), id)
	if err != nil {
		writeErrResponse(rw, err, http.StatusInternalServerError)
		return
	}

	err = s.authorizeUserToApp(r.Context(), user, app, types.ActionGet)
	if err != nil {
		writeErrResponse(rw, errors.New("unauthorized"), http.StatusForbidden)
		return
	}

	status, ok := s.Controller.GetTriggerStatus(app.ID, types.TriggerType(triggerType))
	if !ok {
		// If it's not there, return as not configured
		status = types.TriggerStatus{
			OK:      false,
			Message: "Not configured",
		}
	}

	writeResponse(rw, status, http.StatusOK)
}

// deleteAppAvatar godoc
// @Summary Delete agent avatar
// @Description Delete the agent's avatar image
// @Tags    agents
// @Produce json
// @Param id path string true "Agent ID"
// @Success 200
// @Failure 403 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Router /api/v1/agents/{id}/avatar [delete]
// @Security BearerAuth
func (s *HelixAPIServer) deleteAppAvatar(rw http.ResponseWriter, r *http.Request) {
	user := getRequestUser(r)
	id := getID(r)

	// Get the app to check permissions
	app, err := s.Store.GetApp(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.Error(rw, "app not found", http.StatusNotFound)
			return
		}
		http.Error(rw, err.Error(), http.StatusInternalServerError)
		return
	}

	// Check if user has permission to update the app
	err = s.authorizeUserToApp(r.Context(), user, app, types.ActionUpdate)
	if err != nil {
		http.Error(rw, "unauthorized", http.StatusForbidden)
		return
	}

	// Delete the avatar file
	key := getAvatarKey(id)
	err = s.avatarsBucket.Delete(r.Context(), key)
	if err != nil {
		// Don't return error if file doesn't exist
		if !strings.Contains(err.Error(), "not found") {
			http.Error(rw, "failed to delete avatar", http.StatusInternalServerError)
			return
		}
	}

	// Update app config to remove avatar URL and content type
	app.Config.Helix.Avatar = ""
	app.Config.Helix.AvatarContentType = ""
	_, err = s.Store.UpdateApp(r.Context(), app)
	if err != nil {
		http.Error(rw, "failed to update app", http.StatusInternalServerError)
		return
	}

	rw.WriteHeader(http.StatusOK)
}

// getAppAvatar godoc
// @Summary Get agent avatar
// @Description Get the agent's avatar image
// @Tags    agents
// @Produce image/*
// @Param id path string true "Agent ID"
// @Success 200 {file} binary "Avatar image data"
// @Failure 404 {object} system.HTTPError
// @Router /api/v1/agents/{id}/avatar [get]
// @Security BearerAuth
func (s *HelixAPIServer) getAppAvatar(rw http.ResponseWriter, r *http.Request) {
	id := getID(r)

	// Get the app to check if it exists
	app, err := s.Store.GetApp(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.Error(rw, "app not found", http.StatusNotFound)
			return
		}
		http.Error(rw, err.Error(), http.StatusInternalServerError)
		return
	}

	// Check if app has an avatar
	if app.Config.Helix.Avatar == "" {
		http.Error(rw, "avatar not found", http.StatusNotFound)
		return
	}

	// Read the avatar file
	key := getAvatarKey(id)
	data, err := s.avatarsBucket.ReadAll(r.Context(), key)
	if err != nil {
		http.Error(rw, "avatar not found", http.StatusNotFound)
		return
	}

	rw.Header().Set("Content-Type", avatarContentType(app.Config.Helix.AvatarContentType, data))
	rw.Header().Set("Cache-Control", "no-cache")
	// The avatar is user-supplied and this route is public on the app
	// origin: never sniff it, and send SVG (which can carry script) as a
	// sandboxed download — <img> rendering is unaffected.
	applyServedFilePolicy(rw.Header(), "avatar")
	_, _ = rw.Write(data)
}

// avatarContentType is the type an avatar is served with. The stored value
// is only trusted when it is an image type the upload route could have
// derived; anything else (including a value written through the agent
// config API) is replaced by what the bytes actually are.
func avatarContentType(stored string, data []byte) string {
	if normalized := normalizeAvatarContentType(stored); normalized != "" {
		return normalized
	}
	if detected := normalizeAvatarContentType(http.DetectContentType(data)); detected != "" {
		return detected
	}
	return "application/octet-stream"
}

// normalizeAvatarContentType returns the lowercase media type when it is an
// image type, "" otherwise.
func normalizeAvatarContentType(contentType string) string {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return ""
	}
	mediaType = strings.ToLower(mediaType)
	if !strings.HasPrefix(mediaType, "image/") {
		return ""
	}
	return mediaType
}

func getAvatarKey(id string) string {
	return fmt.Sprintf("/app-avatars/%s", id)
}

// downloadAndExtractZipToKnowledge downloads a zip file from a URL and extracts its contents
// to the specified knowledge filestore path. It handles air-gapped scenarios by marking
// knowledge as failed if the download fails.
func (s *HelixAPIServer) downloadAndExtractZipToKnowledge(ctx context.Context, zipURL, knowledgeStorePath string) error {
	log.Info().
		Str("zip_url", zipURL).
		Str("destination_path", knowledgeStorePath).
		Msg("Starting zip file download and extraction")

	if err := validateSeedZipURL(zipURL); err != nil {
		return fmt.Errorf("rejected seed zip URL: %w", err)
	}

	// Use the SSRF-safe client so any DNS rebind or redirect to a blocked
	// address is rejected at dial time, not just at the URL string level.
	client := newSafeFetchClient(10 * time.Minute)

	req, err := http.NewRequestWithContext(ctx, "GET", zipURL, nil)
	if err != nil {
		return fmt.Errorf("failed to create request for zip URL: %w", err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to download zip file from %s: %w - this may indicate the system is air-gapped or the URL is not accessible", zipURL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("failed to download zip file from %s: HTTP %d %s", zipURL, resp.StatusCode, resp.Status)
	}

	// Check content length if provided by server
	const maxZipSize = 1024 * 1024 * 1024 // 1GB limit
	if resp.ContentLength > maxZipSize {
		return fmt.Errorf("zip file is too large: %d bytes (max allowed: %d bytes)", resp.ContentLength, maxZipSize)
	}

	// Create a temporary file to store the zip
	tempFile, err := os.CreateTemp("", "helix-knowledge-seed-*.zip")
	if err != nil {
		return fmt.Errorf("failed to create temporary file for zip download: %w", err)
	}
	defer os.Remove(tempFile.Name()) // Clean up temp file
	defer tempFile.Close()

	log.Debug().
		Str("temp_file", tempFile.Name()).
		Msg("Created temporary file for zip download")

	// Copy the response body to the temp file with size limit
	limitedReader := io.LimitReader(resp.Body, maxZipSize+1) // +1 to detect if size exceeded
	bytesWritten, err := io.Copy(tempFile, limitedReader)
	if err != nil {
		return fmt.Errorf("failed to download zip file to temporary storage: %w", err)
	}

	if bytesWritten > maxZipSize {
		return fmt.Errorf("zip file exceeded maximum size limit: %d bytes (max allowed: %d bytes)", bytesWritten, maxZipSize)
	}

	log.Info().
		Int64("bytes_downloaded", bytesWritten).
		Msg("Successfully downloaded zip file to temporary storage")

	// Close the temp file to ensure all data is written
	if err := tempFile.Close(); err != nil {
		return fmt.Errorf("failed to close temporary file: %w", err)
	}

	// Open the zip file for reading
	zipReader, err := zip.OpenReader(tempFile.Name())
	if err != nil {
		return fmt.Errorf("failed to open zip file: %w", err)
	}
	defer zipReader.Close()

	log.Info().
		Int("file_count", len(zipReader.File)).
		Msg("Extracting files from zip archive")

	// Extract each file from the zip
	for _, file := range zipReader.File {
		err := s.extractZipFile(ctx, file, knowledgeStorePath)
		if err != nil {
			log.Error().
				Err(err).
				Str("filename", file.Name).
				Msg("Failed to extract file from zip")
			return fmt.Errorf("failed to extract file %s: %w", file.Name, err)
		}
	}

	log.Info().
		Int("extracted_files", len(zipReader.File)).
		Str("destination_path", knowledgeStorePath).
		Int64("total_size", bytesWritten).
		Msg("Successfully extracted all files from zip archive")

	return nil
}

// extractZipFile extracts a single file from a zip archive to the filestore
func (s *HelixAPIServer) extractZipFile(ctx context.Context, file *zip.File, basePath string) error {
	// Skip directories
	if file.FileInfo().IsDir() {
		return nil
	}

	// Open the file in the zip
	fileReader, err := file.Open()
	if err != nil {
		return fmt.Errorf("failed to open file %s in zip: %w", file.Name, err)
	}
	defer fileReader.Close()

	// Entry names come from a user-supplied archive: keep them inside basePath
	// (no "../" into other apps' or users' filestore folders).
	destPath, err := filestore.JoinScopedPath(basePath, file.Name)
	if err != nil {
		return fmt.Errorf("zip entry %q: %w", file.Name, err)
	}

	// Ensure the destination directory exists
	destDir := filepath.Dir(destPath)
	if destDir != "." && destDir != "/" {
		// Create the directory structure
		_, err = s.Controller.Options.Filestore.CreateFolder(ctx, destDir)
		if err != nil {
			log.Debug().
				Err(err).
				Str("directory", destDir).
				Msg("Directory might already exist, continuing")
		}
	}

	// Write the file to the filestore
	_, err = s.Controller.Options.Filestore.WriteFile(ctx, destPath, fileReader)
	if err != nil {
		return fmt.Errorf("failed to write file %s to filestore: %w", destPath, err)
	}

	log.Debug().
		Str("source_file", file.Name).
		Str("destination_path", destPath).
		Int64("file_size", file.FileInfo().Size()).
		Msg("Successfully extracted file from zip")

	return nil
}

// duplicateApp godoc
// @Summary Duplicate agent
// @Description duplicate agent.
// @Tags    agents

// @Success 200
// @Param id path string true "Agent ID"
// @Param name query string false "Optional new name for the agent"
// @Router /api/v1/agents/{id}/duplicate [post]
// @Security BearerAuth
func (s *HelixAPIServer) duplicateApp(_ http.ResponseWriter, r *http.Request) (*types.Agent, *system.HTTPError) {
	user := getRequestUser(r)
	id := getID(r)

	app, err := s.Store.GetApp(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, system.NewHTTPError404(store.ErrNotFound.Error())
		}
		return nil, system.NewHTTPError500(err.Error())
	}

	err = s.authorizeUserToApp(r.Context(), user, app, types.ActionGet)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	// A reader who may not edit the agent may not see its credentials, so
	// the copy they get must not carry them either: an API tool's URL can be
	// pointed anywhere and would send the copied headers there. The copy gets
	// the same masked values a read returns, so it keeps the shape of every
	// header, query parameter and setting for its new owner to fill in.
	if !s.canUpdateApp(r.Context(), user, app) {
		app.Config = maskedAgentConfig(app.Config)
	}

	app.ID = system.GenerateAppID()
	app.Owner = user.ID
	app.OwnerType = user.Type
	app.Updated = time.Now()
	app.AgentKind = ""

	app.Config.Helix.Name = r.URL.Query().Get("name")
	normalizeHelixAgentAssistantSpecs(app)
	for _, assistant := range app.Config.Helix.Assistants {
		if err := types.ValidateCodeAgentModelCompatibility(assistant); err != nil {
			return nil, system.NewHTTPError400(err.Error())
		}
	}

	app, err = s.Store.CreateApp(r.Context(), app)
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}
	return app, nil
}

// listAppMemories godoc
// @Summary List agent memories
// @Description List memories for a specific agent and user
// @Tags    memories
// @Produce json
// @Success 200 {array} types.Memory
// @Router /api/v1/agents/{id}/memories [get]
// @Security BearerAuth
func (s *HelixAPIServer) listAppMemories(_ http.ResponseWriter, r *http.Request) ([]*types.Memory, *system.HTTPError) {
	appID := getID(r)
	user := getRequestUser(r)

	// Get the app to verify it exists and authorize access
	app, err := s.Store.GetApp(r.Context(), appID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, system.NewHTTPError404("App not found")
		}
		return nil, system.NewHTTPError500(err.Error())
	}

	// Authorize user to access the app
	if err := s.authorizeUserToApp(r.Context(), user, app, types.ActionGet); err != nil {
		return nil, system.NewHTTPError403("You do not have access to this app")
	}

	// List memories for the user and app
	memories, err := s.Store.ListMemories(r.Context(), &types.ListMemoryRequest{
		UserID: user.ID,
		AppID:  appID,
	})
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	return memories, nil
}

// deleteAppMemory godoc
// @Summary Delete agent memory
// @Description Delete a specific memory for an agent and user
// @Tags    memories
// @Produce json
// @Success 200
// @Param id path string true "Agent ID"
// @Param memory_id path string true "Memory ID"
// @Router /api/v1/agents/{id}/memories/{memory_id} [delete]
// @Security BearerAuth
func (s *HelixAPIServer) deleteAppMemory(_ http.ResponseWriter, r *http.Request) (*types.Memory, *system.HTTPError) {
	appID := getID(r)
	user := getRequestUser(r)

	// Extract memory ID from the URL path
	memoryID := mux.Vars(r)["memory_id"]

	// Get the app to verify it exists and authorize access
	app, err := s.Store.GetApp(r.Context(), appID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, system.NewHTTPError404("App not found")
		}
		return nil, system.NewHTTPError500(err.Error())
	}

	// Authorize user to access the app
	if err := s.authorizeUserToApp(r.Context(), user, app, types.ActionGet); err != nil {
		return nil, system.NewHTTPError403("You do not have permission to delete memories for this app")
	}

	// Delete the memory
	err = s.Store.DeleteMemory(r.Context(), &types.Memory{
		ID:     memoryID,
		UserID: user.ID,
		AppID:  appID,
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, system.NewHTTPError404("Memory not found")
		}
		log.Error().
			Err(err).
			Str("user_id", user.ID).
			Str("app_id", appID).
			Str("memory_id", memoryID).
			Msg("Failed to delete memory")
		return nil, system.NewHTTPError500(err.Error())
	}

	log.Info().
		Str("user_id", user.ID).
		Str("app_id", appID).
		Str("memory_id", memoryID).
		Msg("Successfully deleted memory")

	return &types.Memory{
		ID: memoryID,
	}, nil
}

// validateSeedZipURL does the cheap up-front URL checks: parseable, scheme is
// http(s), host is present. The real SSRF defence is at dial time - see
// newSafeFetchClient. Doing only the cheap checks here keeps the error path
// fast for obviously-bad input (file://, empty host) without duplicating the
// IP block list that the dialer enforces anyway.
func validateSeedZipURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("parse url: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("scheme %q not allowed (only http/https)", u.Scheme)
	}
	if u.Hostname() == "" {
		return fmt.Errorf("missing host")
	}
	return nil
}

// newSafeFetchClient returns an http.Client that refuses to dial loopback,
// link-local, or cloud-instance-metadata addresses. Knowledge seed URLs come
// from caller-supplied app config; without this guard, a tenant could point
// the API process at `127.0.0.1` (probe internal services) or
// `169.254.169.254` (exfiltrate IAM credentials on cloud-hosted Helix).
//
// We deliberately allow other RFC1918 ranges - downloadAndExtractZipToKnowledge
// is documented as supporting air-gapped deployments seeding from internal
// mirrors. If an operator needs stricter egress control, that belongs at the
// network layer.
//
// Enforcement is at dial time, not URL parse time, so it survives:
//   - DNS rebinding (each Dial does its own resolution)
//   - HTTP redirects to blocked addresses (each followed redirect dials)
//   - Obscure IPv4 literals like 2130706433 or 0x7f.0.0.1 (the resolved IP is
//     checked, not the literal string in the URL)
func newSafeFetchClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			// Reject if ANY resolved address is unsafe - a multi-A-record
			// hostname that includes a blocked IP gets rejected outright
			// rather than trying to pick a "safe" one (which would still
			// leak DNS to the attacker).
			for _, ip := range ips {
				if !isSafeFetchIP(ip.IP) {
					return nil, fmt.Errorf("blocked dial: host %s resolves to %s", host, ip.IP)
				}
			}
			// Pin to the first resolved IP we already checked - prevents the
			// http stack from doing its own second lookup that could return
			// a different (unsafe) IP between our check and the actual dial.
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
		},
		TLSHandshakeTimeout: 10 * time.Second,
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
	}
}

// isSafeFetchIP returns false for any address the seed-zip fetcher must not
// reach. Centralised so the deny set is one list, not scattered.
func isSafeFetchIP(ip net.IP) bool {
	if ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
		return false
	}
	// Cloud instance metadata endpoints. 169.254.169.254 is already covered
	// by IsLinkLocalUnicast on most stacks but we match explicitly so the
	// intent is greppable, and to cover the IPv4-mapped IPv6 form.
	if ip.Equal(net.ParseIP("169.254.169.254")) {
		return false
	}
	if ip.Equal(net.ParseIP("fd00:ec2::254")) {
		return false
	}
	return true
}

// checkNewAPIToolDestinations checks the URL of every API tool on assistant
// that existing (the stored agent, nil on create) does not already call
// against the tools outbound policy. Unchanged URLs are not re-checked, so an
// agent saved before this check existed can still be edited.
func (s *HelixAPIServer) checkNewAPIToolDestinations(ctx context.Context, assistant *types.AssistantConfig, existing *types.App) *system.HTTPError {
	known := map[string]bool{}
	if existing != nil {
		for _, a := range existing.Config.Helix.Assistants {
			for _, api := range a.APIs {
				known[strings.TrimSpace(api.URL)] = true
			}
			for _, tool := range a.Tools {
				if tool != nil && tool.Config.API != nil {
					known[strings.TrimSpace(tool.Config.API.URL)] = true
				}
			}
		}
	}
	policy := netguard.Policy{AllowPrivate: s.Cfg != nil && s.Cfg.Tools.AllowPrivateNetworks}
	for _, tool := range assistant.Tools {
		if tool == nil || tool.ToolType != types.ToolTypeAPI || tool.Config.API == nil {
			continue
		}
		toolURL := strings.TrimSpace(tool.Config.API.URL)
		if known[toolURL] {
			continue
		}
		if err := tools.CheckAPIToolDestination(ctx, policy, toolURL); err != nil {
			return system.NewHTTPError400(fmt.Sprintf("tool %q: %s", tool.Name, err))
		}
	}
	return nil
}
