package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/orgstore"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
)

// domainRegex validates domain format (e.g., "example.com", "sub.example.co.uk")
var domainRegex = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]*[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]*[a-zA-Z0-9])?)+$`)

// validateAndNormalizeDomain validates and normalizes an email domain for auto-join
// Returns the normalized domain (lowercase) or an error if invalid
func validateAndNormalizeDomain(domain string) (string, error) {
	if domain == "" {
		return "", nil // Empty is allowed (clears the domain)
	}

	// Normalize to lowercase
	domain = strings.ToLower(strings.TrimSpace(domain))

	// Reject if starts with @
	if strings.HasPrefix(domain, "@") {
		return "", fmt.Errorf("domain should not start with @, use 'example.com' not '@example.com'")
	}

	// Reject if contains @
	if strings.Contains(domain, "@") {
		return "", fmt.Errorf("domain should not contain @, use 'example.com' not 'user@example.com'")
	}

	// Validate format
	if !domainRegex.MatchString(domain) {
		return "", fmt.Errorf("invalid domain format: %s", domain)
	}

	return domain, nil
}

// listOrganizations godoc
// @Summary List organizations
// @Description List organizations visible to the caller. Non-admins see only orgs they belong to; admins see every org.
// @Description Each org carries the caller's own `member` flag and `viewer_role` (empty when not a member).
// @Tags    providers

// @Success 200 {array} types.Organization
// @Router /api/v1/organizations [get]
// @Security BearerAuth
func (apiServer *HelixAPIServer) listOrganizations(rw http.ResponseWriter, r *http.Request) {
	user := getRequestUser(r)

	// If user is not an admin, filter to only show organizations they're a member of
	if !isAdmin(user) {
		// Get memberships for the current user
		memberships, err := apiServer.Store.ListOrganizationMemberships(r.Context(), &store.ListOrganizationMembershipsQuery{
			UserID: user.ID,
		})
		if err != nil {
			log.Err(err).Msg("error listing organization memberships")
			http.Error(rw, "Internal server error", http.StatusInternalServerError)
			return
		}

		// If user has no memberships, return empty array
		if len(memberships) == 0 {
			writeResponse(rw, []*types.Organization{}, http.StatusOK)
			return
		}

		// Get all organizations the user is a member of. An org-scoped key
		// sees only its own organization, not every org its owner joined.
		visible := make([]*types.OrganizationMembership, 0, len(memberships))
		orgIDs := make([]string, 0, len(memberships))
		for _, membership := range memberships {
			if user.OrganizationID != "" && membership.OrganizationID != user.OrganizationID {
				continue
			}
			visible = append(visible, membership)
			orgIDs = append(orgIDs, membership.OrganizationID)
		}

		found, err := apiServer.Store.ListOrganizations(r.Context(), &store.ListOrganizationsQuery{IDs: orgIDs})
		if err != nil {
			log.Err(err).Msg("error listing organizations")
			http.Error(rw, "Internal server error", http.StatusInternalServerError)
			return
		}
		orgByID := make(map[string]*types.Organization, len(found))
		for _, org := range found {
			orgByID[org.ID] = org
		}

		// Keep membership order; memberships whose org no longer exists are skipped.
		organizations := make([]*types.Organization, 0, len(visible))
		for _, membership := range visible {
			org, ok := orgByID[membership.OrganizationID]
			if !ok {
				continue
			}
			org.Member = true
			org.ViewerRole = membership.Role
			organizations = append(organizations, org)
		}

		apiServer.populateOrgProjectCounts(r.Context(), organizations)

		writeResponse(rw, organizations, http.StatusOK)
		return
	}

	// For admin users, get all organizations (existing behavior)
	organizations, err := apiServer.Store.ListOrganizations(r.Context(), &store.ListOrganizationsQuery{})
	if err != nil {
		log.Err(err).Msg("error listing organizations")
		http.Error(rw, "Internal server error", http.StatusInternalServerError)
		return
	}

	memberships, err := apiServer.Store.ListOrganizationMemberships(r.Context(), &store.ListOrganizationMembershipsQuery{
		UserID: user.ID,
	})
	if err != nil {
		log.Err(err).Msg("error listing organization memberships")
		http.Error(rw, "Internal server error", http.StatusInternalServerError)
		return
	}

	roleByOrgID := make(map[string]types.OrganizationRole, len(memberships))
	for _, membership := range memberships {
		roleByOrgID[membership.OrganizationID] = membership.Role
	}

	for _, organization := range organizations {
		if organization == nil {
			continue
		}
		role, isMember := roleByOrgID[organization.ID]
		organization.Member = isMember
		organization.ViewerRole = role
	}

	apiServer.populateOrgProjectCounts(r.Context(), organizations)

	sort.SliceStable(organizations, func(i, j int) bool {
		iMember := organizations[i] != nil && organizations[i].Member
		jMember := organizations[j] != nil && organizations[j].Member
		if iMember != jMember {
			return iMember
		}

		iDisplayName := ""
		jDisplayName := ""
		if organizations[i] != nil {
			iDisplayName = strings.ToLower(organizations[i].DisplayName)
		}
		if organizations[j] != nil {
			jDisplayName = strings.ToLower(organizations[j].DisplayName)
		}
		if iDisplayName != jDisplayName {
			return iDisplayName < jDisplayName
		}

		iName := ""
		jName := ""
		if organizations[i] != nil {
			iName = strings.ToLower(organizations[i].Name)
		}
		if organizations[j] != nil {
			jName = strings.ToLower(organizations[j].Name)
		}
		return iName < jName
	})

	writeResponse(rw, organizations, http.StatusOK)
}

// populateOrgProjectCounts sets each org's total project count with one query.
// orgs must already be filtered to what the caller may see.
func (apiServer *HelixAPIServer) populateOrgProjectCounts(ctx context.Context, orgs []*types.Organization) {
	orgIDs := make([]string, 0, len(orgs))
	for _, org := range orgs {
		if org != nil {
			orgIDs = append(orgIDs, org.ID)
		}
	}
	if len(orgIDs) == 0 {
		return
	}
	counts, err := apiServer.Store.GetProjectCountsByOrganization(ctx, orgIDs)
	if err != nil {
		log.Err(err).Msg("error getting project counts for organizations")
		return
	}
	for _, org := range orgs {
		if org != nil {
			org.ProjectCount = int(counts[org.ID])
		}
	}
}

// getOrganization godoc
// @Summary Get an organization
// @Description Get an organization
// @Tags    organizations

// @Success 200 {object} types.Organization
// @Router /api/v1/organizations/{id} [get]
func (apiServer *HelixAPIServer) getOrganization(rw http.ResponseWriter, r *http.Request) {
	user := getRequestUser(r)
	reference := mux.Vars(r)["id"]

	// Unknown orgs and orgs the caller cannot see answer the same 404, so the
	// route does not reveal which organization ids or names exist.
	organization, err := apiServer.lookupOrg(r.Context(), reference)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.Error(rw, "Organization not found", http.StatusNotFound)
			return
		}
		log.Err(err).Msg("error getting organization")
		http.Error(rw, "Could not get organization", http.StatusInternalServerError)
		return
	}

	if _, err := apiServer.authorizeOrgMember(r.Context(), user, organization.ID); err != nil {
		// Only a missing membership row or a key scoped to another org is a
		// permission answer. Any other store error (connection failure,
		// timeout) is a server fault: the frontend treats 403/404 as permanent
		// and evicts the user from an org they can fully access.
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, orgstore.ErrKeyOrgScope) {
			http.Error(rw, "Organization not found", http.StatusNotFound)
			return
		}
		log.Err(err).Msg("error checking org membership")
		http.Error(rw, "Could not check org membership", http.StatusInternalServerError)
		return
	}

	writeResponse(rw, organization, http.StatusOK)
}

// normalizeOrgName converts a display name into a URL-safe slug.
// e.g. "My Company Inc." -> "my-company-inc"
func normalizeOrgName(displayName string) string {
	name := strings.ToLower(strings.TrimSpace(displayName))
	// Replace any non-alphanumeric characters with hyphens
	var b strings.Builder
	prevHyphen := false
	for _, ch := range name {
		if (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') {
			b.WriteRune(ch)
			prevHyphen = false
		} else if !prevHyphen && b.Len() > 0 {
			b.WriteByte('-')
			prevHyphen = true
		}
	}
	result := strings.TrimRight(b.String(), "-")
	if result == "" {
		return "org"
	}
	return result
}

// createOrganization godoc
// @Summary Create a new organization
// @Description Create a new organization. Only admin users can create organizations.
// @Tags    organizations
// @Param request    body types.Organization true "Request body with organization configuration.")
// @Success 200 {object} types.Organization
// @Router /api/v1/organizations [post]
// @Security BearerAuth
func (apiServer *HelixAPIServer) createOrganization(rw http.ResponseWriter, r *http.Request) {
	user := getRequestUser(r)

	// Check if user is admin if creation is turned off for non-admins
	if !apiServer.Cfg.Organizations.CreateEnabledForNonAdmins && !user.Admin {
		http.Error(rw, "Organization creation is disabled for non-admin users", http.StatusForbidden)
		return
	}

	organization := &types.Organization{}
	err := json.NewDecoder(r.Body).Decode(organization)
	if err != nil {
		log.Err(err).Msg("error decoding request body")
		http.Error(rw, "Invalid request body", http.StatusBadRequest)
		return
	}

	// If only display_name is provided, auto-generate the URL-safe name from it
	if organization.Name == "" && organization.DisplayName != "" {
		organization.Name = normalizeOrgName(organization.DisplayName)
	}

	if organization.Name == "" {
		http.Error(rw, "Name not specified", http.StatusBadRequest)
		return
	}

	// If display_name wasn't set, use the name as display name
	if organization.DisplayName == "" {
		organization.DisplayName = organization.Name
	}

	// Ensure the name is unique by appending a suffix if needed
	ctx := context.Background()
	baseName := organization.Name
	for i := 0; i < 100; i++ {
		candidate := baseName
		if i > 0 {
			candidate = fmt.Sprintf("%s-%d", baseName, i)
		}
		_, err := apiServer.Store.GetOrganization(ctx, &store.GetOrganizationQuery{Name: candidate})
		if err == store.ErrNotFound {
			organization.Name = candidate
			break
		}
		if err != nil {
			log.Err(err).Msg("error checking organization name uniqueness")
			http.Error(rw, "Could not check organization name", http.StatusInternalServerError)
			return
		}
		// Name exists, try next suffix
		if i == 99 {
			http.Error(rw, "Could not generate a unique organization name", http.StatusConflict)
			return
		}
	}

	organization.Owner = user.ID

	createdOrg, err := apiServer.Store.CreateOrganization(ctx, organization)
	if err != nil {
		log.Err(err).Msg("error creating organization")
		http.Error(rw, "Could not create organization", http.StatusInternalServerError)
		return
	}

	// Create an org membership for the user (owner role)
	_, err = apiServer.Store.CreateOrganizationMembership(ctx, &types.OrganizationMembership{
		OrganizationID: createdOrg.ID,
		UserID:         user.ID,
		Role:           types.OrganizationRoleOwner,
	})
	if err != nil {
		log.Err(err).Msg("error creating organization membership")
		http.Error(rw, "Could not create organization membership", http.StatusInternalServerError)
		return
	}

	// Bootstrap after membership exists so the org service API key is
	// provisioned before the Chief of Staff is seeded and activated.
	bootstrapped := false
	if apiServer.helixOrg != nil && apiServer.helixOrg.scope != nil {
		if err := apiServer.helixOrg.scope.ensureBootstrap(ctx, createdOrg.ID); err != nil {
			log.Warn().Err(err).Str("org_id", createdOrg.ID).Msg("bootstrap new org graph failed")
		} else {
			bootstrapped = true
		}
	}
	if bootstrapped {
		// Tell the creator their Chief of Staff is coming online, so a brand-new
		// org isn't a silent wait while the agent boots before it asks its first
		// question. Informational (no reply) — best-effort.
		if err := (orgMemberNotifier{store: apiServer.Store}).NotifyInfo(ctx, createdOrg.ID, user.ID, string(chiefOfStaffBotID),
			"Chief of Staff is starting up",
			"I'm coming online now and setting things up. I'll reach out with a few questions once I'm ready — no action needed yet."); err != nil {
			log.Warn().Err(err).Str("org_id", createdOrg.ID).Msg("notify chief-of-staff starting-up failed")
		}
	}

	// Seed the roles
	err = apiServer.seedOrganizationRoles(ctx, createdOrg)
	if err != nil {
		log.Err(err).Msg("error seeding organization roles")
		http.Error(rw, "Could not seed organization roles", http.StatusInternalServerError)
		return
	}

	// The consume* helpers save the user row. Give them the stored row, not
	// the request user: that one carries the caller's bearer token and a
	// request-scoped admin flag, which a full-row save would persist.
	if storedUser := apiServer.storedUserForUpdate(ctx, user.ID); storedUser != nil {
		// If an admin pre-stashed trial intent on this user, apply it to this
		// first owned org. Best-effort: logs errors but does not block.
		apiServer.consumeUserTrialIntent(ctx, storedUser, createdOrg.ID)

		// Same for plain admin credit grants (PendingAdminCreditsOnFirstOrg), which
		// are tracked separately from trial intent so an admin can comp credits
		// without entangling them with trial-state UI or revocation flows.
		apiServer.consumeUserAdminCredits(ctx, storedUser, createdOrg.ID)

		// Apply any admin-stashed paid-plan grant (PlanOnFirstOrg) as a
		// PlanOverride on this first org's wallet (out-of-band paid customers).
		apiServer.consumeUserPlanOnFirstOrg(ctx, storedUser, createdOrg.ID)
	}

	writeResponse(rw, createdOrg, http.StatusCreated)
}

// storedUserForUpdate loads a user's stored row for a read-modify-write. The
// users table has token columns only because the request-scoped fields share
// the struct; they are cleared so a save never keeps a bearer token there.
func (apiServer *HelixAPIServer) storedUserForUpdate(ctx context.Context, userID string) *types.User {
	storedUser, err := apiServer.Store.GetUser(ctx, &store.GetUserQuery{ID: userID})
	if err != nil || storedUser == nil {
		log.Warn().Err(err).Str("user_id", userID).Msg("could not load user to apply first-org grants")
		return nil
	}
	scrubUserCredentials(storedUser)
	return storedUser
}

func (apiServer *HelixAPIServer) seedOrganizationRoles(ctx context.Context, org *types.Organization) error {
	for _, role := range types.Roles {
		orgRole := &types.Role{
			ID:             system.GenerateRoleID(),
			OrganizationID: org.ID,
			Name:           role.Name,
			Description:    role.Description,
			Config:         role.Config,
		}

		_, err := apiServer.Store.CreateRole(ctx, orgRole)
		if err != nil {
			return fmt.Errorf("error creating organization role: %w", err)
		}
	}

	return nil
}

// deleteOrganization godoc
// @Summary Delete an organization
// @Description Delete an organization, must be an owner of the organization
// @Tags    organizations

// @Success 200
// @Router /api/v1/organizations/{id} [delete]
// @Security BearerAuth
func (apiServer *HelixAPIServer) deleteOrganization(rw http.ResponseWriter, r *http.Request) {
	user := getRequestUser(r)

	orgID, err := apiServer.resolveOrgID(r.Context(), mux.Vars(r)["id"])
	if err != nil {
		http.Error(rw, "Organization not found", http.StatusNotFound)
		return
	}

	// Check if user is owner
	if _, err = apiServer.authorizeOrgOwner(r.Context(), user, orgID); err != nil {
		writeOrgOwnerAuthzError(rw, err)
		return
	}

	if err := apiServer.purgeOrganization(r.Context(), orgID); err != nil {
		log.Err(err).Str("org_id", orgID).Msg("error deleting organization")
		http.Error(rw, "Could not delete organization", http.StatusInternalServerError)
		return
	}

	rw.WriteHeader(http.StatusOK)
}

// purgeOrganization deletes an organization and everything it owns:
// repositories, running desktops, project web services, artifacts, then the
// organization's rows. Callers authorize first. It stops at the first error
// so a retry can finish the job.
func (apiServer *HelixAPIServer) purgeOrganization(ctx context.Context, orgID string) error {
	repositories, err := apiServer.Store.ListGitRepositories(ctx, &types.ListGitRepositoriesRequest{
		OrganizationID: orgID,
	})
	if err != nil {
		return fmt.Errorf("list repositories: %w", err)
	}
	for _, repository := range repositories {
		if err := apiServer.gitRepositoryService.DeleteRepository(ctx, repository.ID); err != nil {
			return fmt.Errorf("delete repository %s: %w", repository.ID, err)
		}
	}

	// Tear down any running spec-task desktops for this org before deleting
	// the rows that track them. DeleteOrganization only removes DB rows; the
	// containers are owned by the sessions (which it does not delete), so
	// without this they linger until the desktop idle reaper stops them
	// (HELIX_DESKTOP_IDLE_TIMEOUT, default 1h).
	if err := apiServer.stopOrgDesktops(ctx, orgID); err != nil {
		return fmt.Errorf("stop organization desktops: %w", err)
	}

	// Project web services run in their own sandboxes behind public
	// hostnames (default subdomains and custom domains). Deleting the project
	// rows would leave them serving, so tear each one down as project delete
	// does.
	if err := apiServer.teardownOrgWebServices(ctx, orgID); err != nil {
		return fmt.Errorf("tear down organization web services: %w", err)
	}

	if err := apiServer.deleteSandboxes(ctx, &store.ListSandboxesQuery{OrganizationID: orgID}, nil); err != nil {
		return fmt.Errorf("delete organization sandboxes: %w", err)
	}

	// Public artifacts remain independently addressable, so deleting only the
	// project rows would orphan live content. Remove every artifact route and
	// blob owned by the organization before deleting its database graph.
	artifacts, err := apiServer.Store.ListArtifacts(ctx, &store.ListArtifactsQuery{OrganizationID: orgID})
	if err != nil {
		return fmt.Errorf("list organization artifacts: %w", err)
	}
	for _, artifact := range artifacts {
		if err := apiServer.deleteArtifactResources(ctx, artifact); err != nil {
			return fmt.Errorf("delete organization artifact: %w", err)
		}
	}

	if err := apiServer.Store.DeleteOrganization(ctx, orgID); err != nil {
		return fmt.Errorf("delete organization rows: %w", err)
	}
	return nil
}

// deleteSandboxes deletes every live sandbox row matching q through the
// sandbox controller: final billing, key revocation, container (for a
// Sandboxes-API sandbox) and row. Callers run it after their desktop teardown
// (stopOrgDesktops, purgeProject), so a session-backed row normally only has
// its already closed meter left; one whose desktop is still running is
// stopped through the session, and when that desktop's host is gone the row
// is deleted anyway, as the session teardown does.
func (apiServer *HelixAPIServer) deleteSandboxes(ctx context.Context, q *store.ListSandboxesQuery, keep func(*types.Sandbox) bool) error {
	sandboxes, err := apiServer.Store.ListSandboxes(ctx, q)
	if err != nil {
		return fmt.Errorf("list sandboxes: %w", err)
	}
	for _, sandbox := range sandboxes {
		if keep != nil && keep(sandbox) {
			continue
		}
		err := apiServer.sandboxController.Delete(ctx, sandbox.ID)
		switch {
		case err == nil, errors.Is(err, store.ErrNotFound):
		case sandbox.SessionBacked() && sandboxHostGone(err, sandbox.SessionID):
			if err := apiServer.Store.DeleteSandbox(ctx, sandbox.ID); err != nil {
				return fmt.Errorf("delete sandbox %s: %w", sandbox.ID, err)
			}
		default:
			return fmt.Errorf("delete sandbox %s: %w", sandbox.ID, err)
		}
	}
	return nil
}

// teardownOrgWebServices removes the web service (sandbox, public routes and
// enabled state) of every project in the org.
func (apiServer *HelixAPIServer) teardownOrgWebServices(ctx context.Context, orgID string) error {
	projects, err := apiServer.Store.ListProjects(ctx, &store.ListProjectsQuery{OrganizationID: orgID})
	if err != nil {
		return fmt.Errorf("list organization projects: %w", err)
	}
	for _, project := range projects {
		if err := apiServer.webServiceController.Teardown(ctx, project.ID); err != nil {
			return fmt.Errorf("tear down web service of project %s: %w", project.ID, err)
		}
	}
	return nil
}

// stopOrgDesktops stops and soft-deletes every running external-agent desktop
// session in the org. Called on org delete so spec-task sandboxes are torn down
// promptly instead of waiting for the idle reaper.
func (apiServer *HelixAPIServer) stopOrgDesktops(ctx context.Context, orgID string) error {
	sessions, _, err := apiServer.Store.ListSessions(ctx, store.ListSessionsQuery{
		OrganizationID:        orgID,
		AnyOwner:              true,
		IncludeExternalAgents: true,
	})
	if err != nil {
		return fmt.Errorf("list organization desktops: %w", err)
	}
	for _, session := range sessions {
		if session.Metadata.DevContainerID == "" {
			continue
		}
		// A desktop whose sandbox host is gone has nothing left to stop.
		if err := apiServer.externalAgentExecutor.StopDesktop(ctx, session.ID); err != nil && !sandboxHostGone(err, session.ID) {
			return fmt.Errorf("stop desktop %s: %w", session.ID, err)
		}
		if _, err := apiServer.Store.DeleteSession(ctx, session.ID); err != nil {
			return fmt.Errorf("delete desktop session %s: %w", session.ID, err)
		}
	}
	return nil
}

// updateOrganization godoc
// @Summary Update an organization
// @Description Update an organization, must be an owner of the organization
// @Tags    organizations
// @Param request    body types.Organization true "Request body with organization configuration.")
// @Success 200 {object} types.Organization
// @Router /api/v1/organizations/{id} [put]
// @Security BearerAuth
func (apiServer *HelixAPIServer) updateOrganization(rw http.ResponseWriter, r *http.Request) {
	user := getRequestUser(r)

	orgID, err := apiServer.resolveOrgID(r.Context(), mux.Vars(r)["id"])
	if err != nil {
		http.Error(rw, "Organization not found", http.StatusNotFound)
		return
	}

	updatedOrganization := &types.Organization{}
	err = json.NewDecoder(r.Body).Decode(updatedOrganization)
	if err != nil {
		log.Err(err).Msg("error decoding request body")
		http.Error(rw, "Invalid request body", http.StatusBadRequest)
		return
	}

	if _, err = apiServer.authorizeOrgOwner(r.Context(), user, orgID); err != nil {
		writeOrgOwnerAuthzError(rw, err)
		return
	}

	existingOrg, err := apiServer.Store.GetOrganization(r.Context(), &store.GetOrganizationQuery{
		ID: orgID,
	})
	if err != nil {
		log.Err(err).Msg("error getting organization")
		http.Error(rw, "Could not get organization", http.StatusInternalServerError)
		return
	}

	existingOrg.DisplayName = updatedOrganization.DisplayName
	existingOrg.Name = updatedOrganization.Name

	// Handle auto-join domain update
	if updatedOrganization.AutoJoinDomain != existingOrg.AutoJoinDomain {
		normalizedDomain, err := validateAndNormalizeDomain(updatedOrganization.AutoJoinDomain)
		if err != nil {
			http.Error(rw, "Invalid domain: "+err.Error(), http.StatusBadRequest)
			return
		}

		// If setting a domain, check it's not already claimed by another org
		if normalizedDomain != "" {
			existingOrgWithDomain, err := apiServer.Store.GetOrganizationByDomain(r.Context(), normalizedDomain)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				log.Err(err).Msg("error checking domain availability")
				http.Error(rw, "Could not check domain availability", http.StatusInternalServerError)
				return
			}
			if existingOrgWithDomain != nil && existingOrgWithDomain.ID != orgID {
				http.Error(rw, fmt.Sprintf("Domain %s is already claimed by another organization", normalizedDomain), http.StatusConflict)
				return
			}
		}

		existingOrg.AutoJoinDomain = normalizedDomain
		log.Info().
			Str("org_id", orgID).
			Str("domain", normalizedDomain).
			Str("user_id", user.ID).
			Msg("organization auto-join domain updated")
	}

	// Track guidelines changes with versioning
	if updatedOrganization.Guidelines != existingOrg.Guidelines {
		// Save current version to history before updating
		if existingOrg.Guidelines != "" {
			history := &types.GuidelinesHistory{
				ID:             system.GenerateUUID(),
				OrganizationID: orgID,
				Version:        existingOrg.GuidelinesVersion,
				Guidelines:     existingOrg.Guidelines,
				UpdatedBy:      existingOrg.GuidelinesUpdatedBy,
				UpdatedAt:      existingOrg.GuidelinesUpdatedAt,
			}
			if err := apiServer.Store.CreateGuidelinesHistory(r.Context(), history); err != nil {
				log.Warn().Err(err).Str("org_id", orgID).Msg("failed to save guidelines history")
			}
		}

		// Update guidelines with new version
		existingOrg.Guidelines = updatedOrganization.Guidelines
		existingOrg.GuidelinesVersion++
		existingOrg.GuidelinesUpdatedAt = time.Now()
		existingOrg.GuidelinesUpdatedBy = user.ID
	}

	existingOrg, err = apiServer.Store.UpdateOrganization(r.Context(), existingOrg)
	if err != nil {
		log.Err(err).Msg("error updating organization")
		http.Error(rw, "Could not update organization", http.StatusInternalServerError)
		return
	}

	writeResponse(rw, existingOrg, http.StatusOK)
}

// OrganizationDomainInfo contains basic info about an org's auto-join domain
type OrganizationDomainInfo struct {
	OrganizationID   string `json:"organization_id"`
	OrganizationName string `json:"organization_name"`
	AutoJoinDomain   string `json:"auto_join_domain"`
}

// listOrganizationDomains godoc
// @Summary List organization domains (admin only)
// @Description List all organizations that have auto-join domains configured
// @Tags    organizations
// @Success 200 {array} OrganizationDomainInfo
// @Router /api/v1/admin/organization-domains [get]
// @Security BearerAuth
func (apiServer *HelixAPIServer) listOrganizationDomains(rw http.ResponseWriter, r *http.Request) {
	// Get all organizations
	organizations, err := apiServer.Store.ListOrganizations(r.Context(), &store.ListOrganizationsQuery{})
	if err != nil {
		log.Err(err).Msg("error listing organizations")
		http.Error(rw, "Could not list organizations", http.StatusInternalServerError)
		return
	}

	// Filter to only those with domains set
	var result []OrganizationDomainInfo
	for _, org := range organizations {
		if org.AutoJoinDomain != "" {
			result = append(result, OrganizationDomainInfo{
				OrganizationID:   org.ID,
				OrganizationName: org.Name,
				AutoJoinDomain:   org.AutoJoinDomain,
			})
		}
	}

	writeResponse(rw, result, http.StatusOK)
}

// getOrganizationGuidelinesHistory returns the history of guidelines changes for an organization
// @Summary Get organization guidelines history
// @Description Get the version history of guidelines for an organization
// @Tags Organizations
// @Accept json
// @Produce json
// @Param id path string true "Organization ID"
// @Success 200 {array} types.GuidelinesHistory
// @Failure 401 {object} system.HTTPError
// @Failure 403 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Router /api/v1/organizations/{id}/guidelines-history [get]
// @Security BearerAuth
func (apiServer *HelixAPIServer) getOrganizationGuidelinesHistory(rw http.ResponseWriter, r *http.Request) {
	user := getRequestUser(r)
	vars := mux.Vars(r)
	orgID, err := apiServer.resolveOrgID(r.Context(), vars["id"])
	if err != nil {
		http.Error(rw, "Organization not found", http.StatusNotFound)
		return
	}

	if orgID == "" {
		http.Error(rw, "Organization ID is required", http.StatusBadRequest)
		return
	}

	org, err := apiServer.Store.GetOrganization(r.Context(), &store.GetOrganizationQuery{ID: orgID})
	if err != nil {
		http.Error(rw, "Organization not found", http.StatusNotFound)
		return
	}

	// Members (and platform admins) may read; org-scoped keys stay confined
	// to their own organization.
	if _, err := apiServer.authorizeOrgMember(r.Context(), user, org.ID); err != nil {
		http.Error(rw, "Not authorized to view organization guidelines history", http.StatusForbidden)
		return
	}

	history, err := apiServer.Store.ListGuidelinesHistory(r.Context(), orgID, "", "")
	if err != nil {
		log.Error().
			Err(err).
			Str("org_id", orgID).
			Msg("failed to get organization guidelines history")
		http.Error(rw, "Failed to get guidelines history", http.StatusInternalServerError)
		return
	}

	// Populate user display names and emails
	for _, entry := range history {
		if entry.UpdatedBy != "" {
			if u, err := apiServer.Store.GetUser(r.Context(), &store.GetUserQuery{ID: entry.UpdatedBy}); err == nil && u != nil {
				entry.UpdatedByName = u.FullName
				entry.UpdatedByEmail = u.Email
			}
		}
	}

	writeResponse(rw, history, http.StatusOK)
}

// writeOrgMemberAuthzError answers a failed authorizeOrgMember check for a
// route addressed by organization: callers outside the org get the same 404
// as an unknown org, and store failures a generic 500.
func writeOrgMemberAuthzError(rw http.ResponseWriter, err error) {
	if isOutsideTenant(err) {
		http.Error(rw, "Organization not found", http.StatusNotFound)
		return
	}
	log.Err(err).Msg("error checking org membership")
	http.Error(rw, "Could not check org membership", http.StatusInternalServerError)
}

// writeOrgOwnerAuthzError answers a failed authorizeOrgOwner check: callers
// outside the org get the same 404 as an unknown org, members without the
// owner role get 403, and store failures a generic 500.
func writeOrgOwnerAuthzError(rw http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound), errors.Is(err, orgstore.ErrKeyOrgScope):
		http.Error(rw, "Organization not found", http.StatusNotFound)
	case errors.Is(err, orgstore.ErrNotOrgOwner):
		http.Error(rw, "Only organization owners can perform this action", http.StatusForbidden)
	default:
		log.Err(err).Msg("error authorizing org owner")
		http.Error(rw, "Could not authorize org owner", http.StatusInternalServerError)
	}
}
