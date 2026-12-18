package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/helixml/helix/api/pkg/browseregress"
	"github.com/helixml/helix/api/pkg/config"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
)

// authorizeBrowserEgress decides the managed-browser route for a new task
// created through createTaskFromPrompt. Callers must already have passed
// normal task authorization for projectID. Requests that do not ask for a
// route are direct without touching the grant header at all, so ordinary
// app.helix.ml tasks never depend on this configuration.
func (s *HelixAPIServer) authorizeBrowserEgress(ctx context.Context, r *http.Request, requested types.BrowserEgressRoute, projectID string) (types.BrowserEgressRoute, int, error) {
	if requested == "" || requested == types.BrowserEgressDirect {
		return types.BrowserEgressDirect, 0, nil
	}
	var cfg config.BrowserEgress
	if s.Cfg != nil {
		cfg = s.Cfg.BrowserEgress
	}
	authorizer, err := browseregress.NewAuthorizer(cfg.DispatchGrantPublicKeys, cfg.ShedEnrollments)
	if err != nil {
		log.Error().Err(err).Msg("Invalid browser egress configuration")
		return types.BrowserEgressDirect, http.StatusInternalServerError, errors.New("browser egress is misconfigured on this server")
	}
	project, err := s.Store.GetProject(ctx, projectID)
	if err != nil {
		return types.BrowserEgressDirect, http.StatusBadRequest, fmt.Errorf("project not found")
	}
	route, err := authorizer.Authorize(requested, r.Header.Get(browseregress.GrantHeader), project.OrganizationID, project.ID, time.Now())
	if err != nil {
		if errors.Is(err, browseregress.ErrUnknownRoute) {
			return types.BrowserEgressDirect, http.StatusBadRequest, err
		}
		return types.BrowserEgressDirect, http.StatusForbidden, err
	}
	log.Info().
		Str("project_id", project.ID).
		Str("org_id", project.OrganizationID).
		Str("browser_egress", string(route)).
		Msg("Authorized browser egress route from HelixOS dispatch grant")
	return route, 0, nil
}
