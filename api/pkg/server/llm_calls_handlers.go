package server

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
)

// listLLMCalls godoc
// @Summary List LLM calls
// @Description List LLM calls with pagination and optional session filtering
// @Tags    llm_calls
// @Produce json
// @Param metadata_only query bool false "Omit request and response bodies"
// @Param call_id query string false "Filter by call ID"
// @Param   page          query    int     false  "Page number"
// @Param   pageSize      query    int     false  "Page size"
// @Param   session       query    string  false  "Filter by session ID"
// @Param   interaction   query    string  false  "Filter by interaction ID"
// @Success 200 {object} types.PaginatedLLMCalls
// @Router /api/v1/llm_calls [get]
// @Security BearerAuth
func (s *HelixAPIServer) listLLMCalls(_ http.ResponseWriter, r *http.Request) (*types.PaginatedLLMCalls, *system.HTTPError) {
	// Parse query parameters
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || page < 1 {
		page = 1
	}

	pageSize, err := strconv.Atoi(r.URL.Query().Get("pageSize"))
	if err != nil || pageSize < 1 {
		pageSize = 10 // Default page size
	}

	sessionFilter := r.URL.Query().Get("session")
	interactionFilter := r.URL.Query().Get("interaction")

	// Call the ListLLMCalls function from the store with the session filter
	calls, totalCount, err := s.Store.ListLLMCalls(r.Context(), &store.ListLLMCallsQuery{
		MetadataOnly:  r.URL.Query().Get("metadata_only") == "true",
		ID:            r.URL.Query().Get("call_id"),
		Page:          page,
		PerPage:       pageSize,
		SessionID:     sessionFilter,
		InteractionID: interactionFilter,
		AppID:         r.URL.Query().Get("appId"),
	})
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	// Calculate total pages
	totalPages := (int(totalCount) + pageSize - 1) / pageSize

	// Prepare the response
	response := &types.PaginatedLLMCalls{
		Calls:      calls,
		Page:       page,
		PageSize:   pageSize,
		TotalCount: totalCount,
		TotalPages: totalPages,
	}

	return response, nil
}

// listAppLLMCalls godoc
// @Summary List LLM calls
// @Description List user's LLM calls with pagination and optional session filtering for a specific agent
// @Tags    llm_calls
// @Produce json
// @Param   page          query    int     false  "Page number"
// @Param   pageSize      query    int     false  "Page size"
// @Param   session       query    string  false  "Filter by session ID"
// @Param   interaction   query    string  false  "Filter by interaction ID"
// @Success 200 {object} types.PaginatedLLMCalls
// @Router /api/v1/agents/{id}/llm-calls [get]
// @Security BearerAuth
func (s *HelixAPIServer) listAppLLMCalls(_ http.ResponseWriter, r *http.Request) (*types.PaginatedLLMCalls, *system.HTTPError) {
	appID := getID(r)
	user := getRequestUser(r)

	app, err := s.Store.GetApp(r.Context(), appID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, system.NewHTTPError404("app not found")
		}
		return nil, system.NewHTTPError500(err.Error())
	}
	// LLM calls are not scoped by caller user_id and include full prompts and
	// responses, so reading them requires editor access on the app (and
	// restricts global apps to owner/admin).
	if authErr := s.authorizeUserToApp(r.Context(), user, app, types.ActionUpdate); authErr != nil {
		if isOutsideTenant(authErr) {
			return nil, system.NewHTTPError404("app not found")
		}
		return nil, system.NewHTTPError403("access denied")
	}

	// Parse query parameters
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || page < 1 {
		page = 1
	}

	pageSize, err := strconv.Atoi(r.URL.Query().Get("pageSize"))
	if err != nil || pageSize < 1 {
		pageSize = 10 // Default page size
	}

	sessionFilter := r.URL.Query().Get("session")
	interactionFilter := r.URL.Query().Get("interaction")

	// Call the ListLLMCalls function from the store with the session filter
	calls, totalCount, err := s.Store.ListLLMCalls(r.Context(), &store.ListLLMCallsQuery{
		Page:          page,
		PerPage:       pageSize,
		SessionID:     sessionFilter,
		InteractionID: interactionFilter,
		AppID:         appID,
		Order:         "id ASC",
	})
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	// Calculate total pages
	totalPages := (int(totalCount) + pageSize - 1) / pageSize

	// Prepare the response
	response := &types.PaginatedLLMCalls{
		Calls:      calls,
		Page:       page,
		PageSize:   pageSize,
		TotalCount: totalCount,
		TotalPages: totalPages,
	}

	return response, nil
}

// listAppInteractions godoc
// @Summary List interactions
// @Description List interactions with pagination and optional session filtering for a specific agent
// @Tags    interactions
// @Produce json
// @Param   page          query    int     false  "Page number"
// @Param   pageSize      query    int     false  "Page size"
// @Param   session       query    string  false  "Filter by session ID"
// @Param   interaction   query    string  false  "Filter by interaction ID"
// @Param   feedback      query    string  false  "Query by like/dislike"
// @Success 200 {object} types.PaginatedInteractions
// @Router /api/v1/agents/{id}/interactions [get]
// @Security BearerAuth
func (s *HelixAPIServer) listAppInteractions(_ http.ResponseWriter, r *http.Request) (*types.PaginatedInteractions, *system.HTTPError) {
	appID := getID(r)
	user := getRequestUser(r)

	app, err := s.Store.GetApp(r.Context(), appID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, system.NewHTTPError404("app not found")
		}
		return nil, system.NewHTTPError500(err.Error())
	}
	if authErr := s.authorizeUserToApp(r.Context(), user, app, types.ActionGet); authErr != nil {
		if isOutsideTenant(authErr) {
			return nil, system.NewHTTPError404("app not found")
		}
		return nil, system.NewHTTPError403("access denied")
	}

	// Parse query parameters. Page is 0-indexed (matches the store's offset = Page * PerPage).
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || page < 0 {
		page = 0
	}

	pageSize, err := strconv.Atoi(r.URL.Query().Get("pageSize"))
	if err != nil || pageSize < 1 {
		pageSize = 10 // Default page size
	}

	feedback := r.URL.Query().Get("feedback")
	sessionID := r.URL.Query().Get("session")
	interactionID := r.URL.Query().Get("interaction")

	switch feedback {
	case "like", "dislike":
		// OK
	case "":
		// OK as well
	default:
		// Invalid feedback
		return nil, system.NewHTTPError400("invalid feedback")
	}

	query := &types.ListInteractionsQuery{
		AppID:         appID,
		Page:          page,
		PerPage:       pageSize,
		SessionID:     sessionID,
		InteractionID: interactionID,
		UserID:        user.ID,
		Feedback:      feedback,
		Order:         "created DESC, id DESC",
	}

	if query.Feedback != "" {
		// Feedback across all users is an editor view. A reader must not be
		// able to dump other users' interactions by adding ?feedback=like.
		if authErr := s.authorizeUserToApp(r.Context(), user, app, types.ActionUpdate); authErr == nil {
			query.UserID = ""
		}
	}

	// Call the ListLLMCalls function from the store with the session filter
	interactions, totalCount, err := s.Store.ListInteractions(r.Context(), query)
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	// Calculate total pages
	totalPages := (int(totalCount) + pageSize - 1) / pageSize

	// Prepare the response
	response := &types.PaginatedInteractions{
		Interactions: interactions,
		Page:         page,
		PageSize:     pageSize,
		TotalCount:   totalCount,
		TotalPages:   totalPages,
	}

	return response, nil
}

// listAppStepInfo godoc
// @Summary List step info
// @Description List step info for a specific agent and interaction ID, used to build the timeline of events
// @Tags    step_info
// @Produce json
// @Param   interactionId query    string  false  "Interaction ID"
// @Success 200 {array} types.StepInfo
// @Router /api/v1/agents/{id}/step-info [get]
// @Security BearerAuth
func (s *HelixAPIServer) listAppStepInfo(_ http.ResponseWriter, r *http.Request) ([]*types.StepInfo, *system.HTTPError) {
	appID := getID(r)
	user := getRequestUser(r)

	interactionID := r.URL.Query().Get("interactionId")

	app, err := s.Store.GetApp(r.Context(), appID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, system.NewHTTPError404("app not found")
		}
		return nil, system.NewHTTPError500(err.Error())
	}
	// Step info is not scoped by caller user_id and exposes tool/step
	// timelines across users of the app, so require editor access.
	if authErr := s.authorizeUserToApp(r.Context(), user, app, types.ActionUpdate); authErr != nil {
		if isOutsideTenant(authErr) {
			return nil, system.NewHTTPError404("app not found")
		}
		return nil, system.NewHTTPError403("access denied")
	}

	stepInfos, err := s.Store.ListStepInfos(r.Context(), &store.ListStepInfosQuery{
		AppID:         appID,
		InteractionID: interactionID,
	})
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	return stepInfos, nil
}
