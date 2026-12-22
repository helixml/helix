package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/agent"
	"github.com/helixml/helix/api/pkg/agent/skill/mcp"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
)

// handleListSkills returns the list of available YAML skills
// listSkills godoc
// @Summary List YAML skills
// @Description List all available YAML-based skills
// @Tags    skills
// @Param   category query string false "Filter by category"
// @Param   provider query string false "Filter by OAuth provider"
// @Success 200 {object} types.SkillsListResponse
// @Router /api/v1/skills [get]
// @Security BearerAuth
func (s *HelixAPIServer) handleListSkills(_ http.ResponseWriter, r *http.Request) (*types.SkillsListResponse, error) {
	user := getRequestUser(r)
	if user == nil {
		return nil, fmt.Errorf("unauthorized")
	}

	// Get query parameters
	category := r.URL.Query().Get("category")
	provider := r.URL.Query().Get("provider")

	log.Debug().
		Str("user_id", user.ID).
		Str("category", category).
		Str("provider", provider).
		Msg("Listing skills")

	var skills []*types.SkillDefinition

	// Filter by category and provider if specified
	if category != "" && provider != "" {
		// Need to manually filter for both
		allSkills := s.skillManager.ListSkills()
		for _, skill := range allSkills {
			if skill.Category == category && skill.OAuthProvider == provider {
				skills = append(skills, skill)
			}
		}
	} else if category != "" {
		skills = s.skillManager.ListSkillsByCategory(category)
	} else if provider != "" {
		skills = s.skillManager.ListSkillsByProvider(provider)
	} else {
		skills = s.skillManager.ListSkills()
	}

	// Convert to response format
	skillDefinitions := make([]types.SkillDefinition, len(skills))
	for i, skill := range skills {
		skillDefinitions[i] = *skill
	}

	response := &types.SkillsListResponse{
		Skills: skillDefinitions,
		Count:  len(skillDefinitions),
	}

	log.Info().
		Int("count", len(skillDefinitions)).
		Str("user_id", user.ID).
		Msg("Retrieved skills")

	return response, nil
}

// handleGetSkill returns a specific skill by ID
// getSkill godoc
// @Summary Get a skill by ID
// @Description Get details of a specific YAML skill
// @Tags    skills
// @Param   id path string true "Skill ID"
// @Success 200 {object} types.SkillDefinition
// @Router /api/v1/skills/{id} [get]
// @Security BearerAuth
func (s *HelixAPIServer) handleGetSkill(_ http.ResponseWriter, r *http.Request) (*types.SkillDefinition, error) {
	user := getRequestUser(r)
	if user == nil {
		return nil, fmt.Errorf("unauthorized")
	}

	// Extract skill ID from URL
	vars := mux.Vars(r)
	skillID := vars["id"]

	log.Debug().
		Str("user_id", user.ID).
		Str("skill_id", skillID).
		Msg("Getting skill")

	skill, err := s.skillManager.GetSkill(skillID)
	if err != nil {
		log.Error().Err(err).
			Str("skill_id", skillID).
			Str("user_id", user.ID).
			Msg("Failed to get skill")
		return nil, fmt.Errorf("skill not found: %w", err)
	}

	log.Info().
		Str("skill_id", skillID).
		Str("user_id", user.ID).
		Msg("Retrieved skill")

	return skill, nil
}

// handleReloadSkills reloads all skills from the filesystem
// reloadSkills godoc
// @Summary Reload skills
// @Description Reload all YAML skills from the filesystem
// @Tags    skills
// @Success 200 {object} map[string]string
// @Router /api/v1/skills/reload [post]
// @Security BearerAuth
func (s *HelixAPIServer) handleReloadSkills(_ http.ResponseWriter, r *http.Request) (map[string]string, error) {
	user := getRequestUser(r)
	if user == nil {
		return nil, fmt.Errorf("unauthorized")
	}

	// Only admin users can reload skills
	if !user.Admin {
		return nil, fmt.Errorf("unauthorized: admin access required")
	}

	log.Info().
		Str("user_id", user.ID).
		Msg("Reloading skills")

	// Reload skills
	err := s.skillManager.ReloadSkills(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to reload skills")
		return nil, fmt.Errorf("failed to reload skills: %w", err)
	}

	skillCount := s.skillManager.GetSkillCount()

	log.Info().
		Int("skill_count", skillCount).
		Str("user_id", user.ID).
		Msg("Skills reloaded successfully")

	return map[string]string{
		"status":  "success",
		"message": fmt.Sprintf("Successfully reloaded %d skills", skillCount),
	}, nil
}

// handleValidateMcpSkill - validates MCP skill configuration
// validateMcpSkill godoc
// @Summary Validate MCP skill configuration
// @Description Validate MCP skill configuration
// @Tags    skills
// @Param   request body types.AssistantMCP true "MCP skill configuration"
// @Success 200 {object} types.ToolMCPClientConfig
// @Router /api/v1/skills/validate [post]
// @Security BearerAuth
func (s *HelixAPIServer) handleValidateMcpSkill(_ http.ResponseWriter, r *http.Request) (*types.ToolMCPClientConfig, error) {
	user := getRequestUser(r)
	if user == nil {
		return nil, fmt.Errorf("unauthorized")
	}

	var config types.AssistantMCP
	if err := json.NewDecoder(r.Body).Decode(&config); err != nil {
		return nil, jsonDecodeHTTPError(err)
	}

	resp, err := mcp.InitializeMCPClientSkill(context.Background(), s.mcpClientGetter, agent.Meta{
		UserID: user.ID,
	}, s.oauthManager, &config)
	if err != nil {
		log.Error().Err(err).Msg("failed to initialize MCP client skill")
	}

	return resp, err
}

// handleEnableSkill enables a marketplace skill on an app. For autoProvision MCP skills
// (like code-intelligence) the Kodit MCP URL and auth token are derived server-side —
// no user input is required.
//
// enableSkill godoc
// @Summary Enable a marketplace skill on an agent
// @Description Enable a marketplace skill on an agent. For autoProvision MCP skills the server generates URL and auth automatically.
// @Tags    skills
// @Param   id   path string true "Agent ID"
// @Param   skill path string true "Skill name (e.g. code-intelligence)"
// @Success 200 {object} types.Agent
// @Router /api/v1/agents/{id}/skills/{skill}/enable [post]
// @Security BearerAuth
func (s *HelixAPIServer) handleEnableSkill(_ http.ResponseWriter, r *http.Request) (*types.App, *system.HTTPError) {
	user := getRequestUser(r)
	if user == nil {
		return nil, system.NewHTTPError401("unauthorized")
	}
	if isScopedAPIKeyCaller(user) {
		return nil, system.NewHTTPError403("a scoped API key cannot enable skills that embed a personal API key; sign in or use a personal API key")
	}

	vars := mux.Vars(r)
	appID := vars["id"]
	skillName := vars["skill"]

	// Fetch the app and authorize.
	app, err := s.Store.GetApp(r.Context(), appID)
	if err != nil {
		return nil, system.NewHTTPError404(fmt.Sprintf("app not found: %s", err))
	}
	if authErr := s.authorizeUserToApp(r.Context(), user, app, types.ActionUpdate); authErr != nil {
		return nil, system.NewHTTPError403(authErr.Error())
	}

	// Look up the skill definition.
	skillDef, err := s.skillManager.GetSkill(skillName)
	if err != nil {
		return nil, system.NewHTTPError404(fmt.Sprintf("skill not found: %s", err))
	}

	// Only autoProvision MCP skills are supported by this endpoint.
	if skillDef.MCP == nil || !skillDef.MCP.AutoProvision {
		return nil, system.NewHTTPError400(fmt.Sprintf("skill %q does not support auto-provisioning via this endpoint", skillName))
	}

	// Get the user's API key (used as the bearer token for Kodit).
	// ListAPIKeys returns keys ordered by creation date; we use the first (oldest)
	// to provide a stable, predictable choice when the user has multiple keys.
	keys, err := s.Store.ListAPIKeys(r.Context(), &store.ListAPIKeysQuery{
		Owner:     user.ID,
		OwnerType: user.Type,
		Type:      types.APIkeytypeAPI,
	})
	if err != nil {
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to list API keys: %s", err))
	}
	var apiKey string
	for _, key := range keys {
		if key.IsPersonal() && !types.IsHashedAPIKey(key.Key) {
			apiKey = key.Key
			break
		}
	}
	if apiKey == "" {
		return nil, system.NewHTTPError500("no personal API key found for user — create one first")
	}

	// Build the Kodit MCP URL from the server's own base URL.
	koditURL := s.Cfg.WebServer.URL + "/api/v1/mcp/kodit"

	mcpEntry := types.AssistantMCP{
		Name:      skillDef.DisplayName,
		Transport: skillDef.MCP.Transport,
		URL:       koditURL,
		Headers: map[string]string{
			"Authorization": "Bearer " + apiKey,
		},
	}

	// Ensure there is at least one assistant.
	if len(app.Config.Helix.Assistants) == 0 {
		app.Config.Helix.Assistants = []types.AssistantConfig{{}}
	}

	// Idempotency: skip if the skill is already configured (same display name).
	for _, existing := range app.Config.Helix.Assistants[0].MCPs {
		if existing.Name == mcpEntry.Name {
			s.redactAppForUser(r.Context(), user, app)
			return app, nil
		}
	}

	app.Config.Helix.Assistants[0].MCPs = append(app.Config.Helix.Assistants[0].MCPs, mcpEntry)

	updated, err := s.Store.UpdateApp(r.Context(), app)
	if err != nil {
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to update app: %s", err))
	}

	log.Info().
		Str("user_id", user.ID).
		Str("app_id", appID).
		Str("skill", skillName).
		Str("kodit_url", koditURL).
		Msg("Enabled skill on app")

	s.redactAppForUser(r.Context(), user, updated)
	return updated, nil
}
