package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/gorilla/mux"
	azuredevops "github.com/helixml/helix/api/pkg/agent/skill/azure_devops"
	"github.com/helixml/helix/api/pkg/agent/skill/github"
	"github.com/helixml/helix/api/pkg/agent/skill/gitlab"
	"github.com/helixml/helix/api/pkg/crypto"
	"github.com/helixml/helix/api/pkg/orgstore"
	"github.com/helixml/helix/api/pkg/services"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
)

func redactGitRepository(repo *types.GitRepository) *types.GitRepository {
	if repo == nil {
		return nil
	}

	redacted := *repo
	redacted.Password = ""
	if repo.GitHub != nil {
		github := *repo.GitHub
		github.PersonalAccessToken = ""
		github.PrivateKey = ""
		github.WebhookSecret = ""
		redacted.GitHub = &github
	}
	if repo.GitLab != nil {
		gitlab := *repo.GitLab
		gitlab.PersonalAccessToken = ""
		redacted.GitLab = &gitlab
	}
	if repo.AzureDevOps != nil {
		azureDevOps := *repo.AzureDevOps
		azureDevOps.PersonalAccessToken = ""
		azureDevOps.ClientSecret = ""
		redacted.AzureDevOps = &azureDevOps
	}
	if repo.Bitbucket != nil {
		bitbucket := *repo.Bitbucket
		bitbucket.AppPassword = ""
		redacted.Bitbucket = &bitbucket
	}
	return &redacted
}

func redactGitRepositories(repos []*types.GitRepository) []*types.GitRepository {
	if repos == nil {
		return nil
	}
	redacted := make([]*types.GitRepository, len(repos))
	for i, repo := range repos {
		redacted[i] = redactGitRepository(repo)
	}
	return redacted
}

// createGitRepository creates a new git repository
// @Summary Create git repository
// @Description Create a new git repository on the server
// @Tags git-repositories
// @Accept json
// @Produce json
// @Param repository body types.GitRepositoryCreateRequest true "Repository creation request"
// @Success 201 {object} types.GitRepository
// @Failure 400 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router /api/v1/git/repositories [post]
// @Security BearerAuth
func (s *HelixAPIServer) createGitRepository(w http.ResponseWriter, r *http.Request) {
	var request types.GitRepositoryCreateRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, jsonDecodeErrorMessage(err), http.StatusBadRequest)
		return
	}

	user := getRequestUser(r)
	if user == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if isAgentScopedKey(user) || holdsAgentKey(user) || user.AppID != "" {
		http.Error(w, errAgentKeyRepositoryAdmin.Error(), http.StatusForbidden)
		return
	}

	if request.OrganizationID != "" {
		org, err := s.lookupOrg(r.Context(), request.OrganizationID)
		if err != nil {
			writeErrResponse(w, err, http.StatusNotFound)
			return
		}
		request.OrganizationID = org.ID

		_, err = s.authorizeOrgMember(r.Context(), user, request.OrganizationID)
		if err != nil {
			writeErrResponse(w, err, http.StatusForbidden)
			return
		}
	}

	if request.ProjectID != "" {
		project, err := s.Store.GetProject(r.Context(), request.ProjectID)
		if err != nil {
			writeStoreLookupError(w, err, "project")
			return
		}
		if err := s.authorizeUserToProject(r.Context(), user, project, types.ActionUpdate); err != nil {
			if isOutsideTenant(err) {
				http.Error(w, "project not found", http.StatusNotFound)
				return
			}
			http.Error(w, "not authorized to update this project", http.StatusForbidden)
			return
		}
		if request.OrganizationID != "" && request.OrganizationID != project.OrganizationID {
			http.Error(w, "repository must be in the same organization as the project", http.StatusBadRequest)
			return
		}
		if request.OrganizationID == "" {
			request.OrganizationID = project.OrganizationID
		}
	}

	if err := orgstore.EnforceKeyOrgScope(user, request.OrganizationID); err != nil {
		writeErrResponse(w, err, http.StatusForbidden)
		return
	}

	// Validate required fields
	if request.Name == "" {
		http.Error(w, "Repository name is required", http.StatusBadRequest)
		return
	}
	if request.OwnerID == "" {
		http.Error(w, "Owner ID is required", http.StatusBadRequest)
		return
	}
	// A repository falls back to its owner's stored credentials, so a caller
	// may only create repositories they own.
	if request.OwnerID != user.ID && !user.Admin {
		http.Error(w, "Owner ID must be the authenticated user", http.StatusForbidden)
		return
	}
	if request.RepoType == "" {
		request.RepoType = types.GitRepositoryTypeCode
	}
	if request.ExternalURL != "" && rejectDisallowedOutboundURL(r.Context(), w, s.gitProviderURLPolicy(), "external_url", request.ExternalURL) {
		return
	}
	if request.AzureDevOps != nil && request.AzureDevOps.OrganizationURL != "" {
		if err := azuredevops.CheckOrganizationURL(r.Context(), s.gitProviderURLPolicy(), request.AzureDevOps.OrganizationURL); err != nil {
			log.Warn().Err(err).Str("field", "azure_devops.organization_url").Msg("rejected outbound URL")
			http.Error(w, "azure_devops.organization_url must be an https URL of an allowed destination", http.StatusBadRequest)
			return
		}
	}

	// A pinned OAuth connection's token is sent to the repository's external
	// URL, which the caller chooses. Only the connection's own user with an
	// unscoped personal credential may pin it.
	if request.OAuthConnectionID != "" {
		if err := authorizePersonalGitConnectionScope(user); err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		connection, err := s.Store.GetOAuthConnection(r.Context(), request.OAuthConnectionID)
		if err != nil {
			http.Error(w, "Referenced OAuth connection not found", http.StatusBadRequest)
			return
		}
		if err := authorizePersonalGitConnection(user, connection.UserID); err != nil {
			http.Error(w, "OAuth connection does not belong to this user", http.StatusForbidden)
			return
		}
	}

	// If a saved PAT connection is referenced, look up the connection, decrypt the
	// token, and populate the provider-specific settings so the service layer can
	// build an authenticated clone URL without needing encryption key access.
	if request.GitProviderConnectionID != "" {
		if err := authorizePersonalGitConnectionScope(user); err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		connection, err := s.Store.GetGitProviderConnection(r.Context(), request.GitProviderConnectionID)
		if err != nil {
			http.Error(w, "Referenced git provider connection not found", http.StatusBadRequest)
			return
		}
		if err := authorizePersonalGitConnection(user, connection.UserID); err != nil {
			http.Error(w, "Git provider connection does not belong to this user", http.StatusForbidden)
			return
		}
		encryptionKey, err := s.getEncryptionKey()
		if err != nil {
			log.Error().Err(err).Msg("Failed to get encryption key for git provider connection")
			http.Error(w, "Failed to decrypt connection credentials", http.StatusInternalServerError)
			return
		}
		decryptedToken, err := crypto.DecryptAES256GCM(connection.Token, encryptionKey)
		if err != nil {
			log.Error().Err(err).Msg("Failed to decrypt git provider connection token")
			http.Error(w, "Failed to decrypt connection credentials", http.StatusInternalServerError)
			return
		}
		token := string(decryptedToken)

		switch connection.ProviderType {
		case types.ExternalRepositoryTypeGitHub:
			if request.GitHub == nil {
				request.GitHub = &types.GitHub{}
			}
			request.GitHub.PersonalAccessToken = token
			if connection.BaseURL != "" && request.GitHub.BaseURL == "" {
				request.GitHub.BaseURL = connection.BaseURL
			}
		case types.ExternalRepositoryTypeGitLab:
			if request.GitLab == nil {
				request.GitLab = &types.GitLab{}
			}
			request.GitLab.PersonalAccessToken = token
			if connection.BaseURL != "" && request.GitLab.BaseURL == "" {
				request.GitLab.BaseURL = connection.BaseURL
			}
		case types.ExternalRepositoryTypeADO:
			if request.AzureDevOps == nil {
				request.AzureDevOps = &types.AzureDevOps{}
			}
			request.AzureDevOps.PersonalAccessToken = token
			if connection.OrganizationURL != "" && request.AzureDevOps.OrganizationURL == "" {
				request.AzureDevOps.OrganizationURL = connection.OrganizationURL
			}
		case types.ExternalRepositoryTypeBitbucket:
			if request.Bitbucket == nil {
				request.Bitbucket = &types.Bitbucket{}
			}
			request.Bitbucket.AppPassword = token
			if connection.AuthUsername != "" {
				decryptedUsername, err := crypto.DecryptAES256GCM(connection.AuthUsername, encryptionKey)
				if err == nil {
					request.Bitbucket.Username = string(decryptedUsername)
				}
			}
		}
	}

	// Pass API key for Kodit to clone repos via Helix's internal git server
	if request.KoditIndexing {
		apiKey, err := s.getOrCreateUserAPIKey(r.Context(), user)
		if err != nil {
			http.Error(w, fmt.Sprintf("Failed to get/create API key for Kodit indexing: %s", err.Error()), http.StatusInternalServerError)
			return
		}
		request.KoditAPIKey = apiKey
	}

	// Set creator credentials for git commits
	// Enterprise ADO deployments reject commits with non-corporate email addresses
	request.CreatorName = user.FullName
	request.CreatorEmail = user.Email

	// Create repository
	repository, err := s.gitRepositoryService.CreateRepository(r.Context(), &request)
	if err != nil {
		log.Error().Err(err).Msg("Failed to create git repository")
		http.Error(w, fmt.Sprintf("Failed to create repository: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(redactGitRepository(repository))
}

// redirectsRepositoryUpstream reports whether an update changes where the
// repository's stored credentials are sent.
func redirectsRepositoryUpstream(existing *types.GitRepository, request *types.GitRepositoryUpdateRequest) bool {
	if request.ExternalURL != "" && request.ExternalURL != existing.ExternalURL {
		return true
	}
	if request.ExternalType != "" && request.ExternalType != existing.ExternalType {
		return true
	}
	if request.AzureDevOps != nil && request.AzureDevOps.OrganizationURL != "" &&
		(existing.AzureDevOps == nil || request.AzureDevOps.OrganizationURL != existing.AzureDevOps.OrganizationURL) {
		return true
	}
	return false
}

// getGitRepository retrieves repository information by ID
// @Summary Get git repository
// @Description Get information about a specific git repository
// @Tags git-repositories
// @Produce json
// @Param id path string true "Repository ID"
// @Success 200 {object} types.GitRepository
// @Failure 404 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router /api/v1/git/repositories/{id} [get]
// @Security BearerAuth
func (s *HelixAPIServer) getGitRepository(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	repoID := vars["id"]
	if repoID == "" {
		http.Error(w, "Repository ID is required", http.StatusBadRequest)
		return
	}

	user := getRequestUser(r)

	repository, err := s.gitRepositoryService.GetRepository(r.Context(), repoID)
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to get git repository")
		writeStoreLookupError(w, err, "repository")
		return
	}

	if err := s.authorizeUserToRepository(r.Context(), user, repository, types.ActionGet); err != nil {
		writeRepositoryAuthzError(w, err)
		return
	}

	writeResponse(w, redactGitRepository(repository), http.StatusOK)
}

// updateGitRepository updates an existing git repository
// @Summary Update git repository
// @Description Update an existing git repository's metadata
// @Tags git-repositories
// @Accept json
// @Produce json
// @Param id path string true "Repository ID"
// @Param repository body types.GitRepositoryUpdateRequest true "Repository update request"
// @Success 200 {object} types.GitRepository
// @Failure 400 {object} types.APIError
// @Failure 404 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router /api/v1/git/repositories/{id} [put]
// @Security BearerAuth
func (s *HelixAPIServer) updateGitRepository(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	repoID := vars["id"]
	if repoID == "" {
		http.Error(w, "Repository ID is required", http.StatusBadRequest)
		return
	}

	user := getRequestUser(r)

	var request types.GitRepositoryUpdateRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, jsonDecodeErrorMessage(err), http.StatusBadRequest)
		return
	}

	// Get existing metadata only — a failed external clone (e.g. bad
	// credentials) must not block fixing those credentials via this endpoint.
	existing, err := s.gitRepositoryService.GetRepositoryMetadata(r.Context(), repoID)
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to get existing git repository")
		http.Error(w, fmt.Sprintf("Failed to get existing repository: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	if err := s.authorizeUserToRepository(r.Context(), user, existing, types.ActionUpdate); err != nil {
		writeRepositoryAuthzError(w, err)
		return
	}
	if request.ExternalURL != "" && rejectDisallowedOutboundURL(r.Context(), w, s.gitProviderURLPolicy(), "external_url", request.ExternalURL) {
		return
	}
	if request.AzureDevOps != nil && request.AzureDevOps.OrganizationURL != "" {
		if err := azuredevops.CheckOrganizationURL(r.Context(), s.gitProviderURLPolicy(), request.AzureDevOps.OrganizationURL); err != nil {
			log.Warn().Err(err).Str("field", "azure_devops.organization_url").Msg("rejected outbound URL")
			http.Error(w, "azure_devops.organization_url must be an https URL of an allowed destination", http.StatusBadRequest)
			return
		}
	}

	// The stored credentials (password, PATs, the pinned OAuth connection)
	// belong to the repository owner and are sent to the external URL on every
	// sync. A collaborator with update access must not be able to point them at
	// another host; the owner, an owner of the repository's org and a system
	// admin may.
	if redirectsRepositoryUpstream(existing, &request) && !s.canRedirectRepositoryUpstream(r.Context(), user, existing) {
		http.Error(w, "Only the repository owner or an organization owner can change its external URL or type", http.StatusForbidden)
		return
	}

	// Get API key for Kodit to clone repos via Helix's git server
	// Needed when enabling KoditIndexing for ANY repository (external repos are mirrored to Helix)
	var koditAPIKey string
	if request.KoditIndexing != nil && *request.KoditIndexing && !existing.KoditIndexing {
		if user.TokenType == types.TokenTypeAPIKey {
			// User authenticated with API key - use it directly
			koditAPIKey = user.Token
		} else {
			// User authenticated via session - look up or create an API key
			apiKey, err := s.getOrCreateUserAPIKey(r.Context(), user)
			if err != nil {
				log.Warn().Err(err).Str("user_id", user.ID).Msg("Failed to get/create API key for Kodit indexing")
			} else {
				koditAPIKey = apiKey
			}
		}
	}

	repository, err := s.gitRepositoryService.UpdateRepository(r.Context(), repoID, &request, koditAPIKey)
	if errors.Is(err, services.ErrDefaultBranchNotFound) {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to update git repository")
		http.Error(w, fmt.Sprintf("Failed to update repository: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(redactGitRepository(repository))
}

// deleteGitRepository deletes a git repository
// @Summary Delete git repository
// @Description Delete a git repository and its metadata
// @Tags git-repositories
// @Param id path string true "Repository ID"
// @Success 204 "No Content"
// @Failure 404 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router /api/v1/git/repositories/{id} [delete]
// @Security BearerAuth
func (s *HelixAPIServer) deleteGitRepository(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	repoID := vars["id"]
	if repoID == "" {
		http.Error(w, "Repository ID is required", http.StatusBadRequest)
		return
	}

	user := getRequestUser(r)

	// Metadata only — deletion must work even when the external clone failed
	// (e.g. authentication error), otherwise the repository is undeletable.
	existing, err := s.gitRepositoryService.GetRepositoryMetadata(r.Context(), repoID)
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to get existing git repository")
		http.Error(w, fmt.Sprintf("Failed to get existing repository: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	if err := s.authorizeUserToRepository(r.Context(), user, existing, types.ActionDelete); err != nil {
		writeRepositoryAuthzError(w, err)
		return
	}

	err = s.gitRepositoryService.DeleteRepository(r.Context(), repoID)
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to delete git repository")
		http.Error(w, fmt.Sprintf("Failed to delete repository: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// listGitRepositories lists all repositories, optionally filtered by owner
// @Summary List git repositories
// @Description List all git repositories, optionally filtered by owner, type, and project
// @Tags git-repositories
// @Produce json
// @Param owner_id query string false "Filter by owner ID"
// @Param repo_type query string false "Filter by repository type"
// @Param organization_id query string false "Filter by organization ID"
// @Param project_id query string false "Filter by project ID"
// @Success 200 {array} types.GitRepository
// @Failure 500 {object} types.APIError
// @Router /api/v1/git/repositories [get]
// @Security BearerAuth
func (s *HelixAPIServer) listGitRepositories(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	ownerID := r.URL.Query().Get("owner_id")
	repoType := r.URL.Query().Get("repo_type")
	orgID := r.URL.Query().Get("organization_id")
	projectID := r.URL.Query().Get("project_id")

	user := getRequestUser(r)
	if orgID == "" && user.TokenType == types.TokenTypeAPIKey {
		orgID = user.OrganizationID
	}

	// Without an org or project scope the list is confined to the caller's
	// own repositories; only admins may list across tenants.
	if orgID == "" && projectID == "" && !isAdmin(user) {
		if ownerID != "" && ownerID != user.ID {
			writeErrResponse(w, errors.New("cannot list another user's repositories"), http.StatusForbidden)
			return
		}
		ownerID = user.ID
	}

	var orgMembership *types.OrganizationMembership
	if orgID != "" {
		var err error
		org, err := s.lookupOrg(ctx, orgID)
		if err != nil {
			writeErrResponse(w, err, http.StatusNotFound)
			return
		}
		orgID = org.ID

		orgMembership, err = s.authorizeOrgMember(ctx, user, orgID)
		if err != nil {
			writeErrResponse(w, err, http.StatusForbidden)
			return
		}
	}

	// If filtering by project, verify user has access to the project
	if projectID != "" {
		if err := s.authorizeUserToProjectByID(ctx, user, projectID, types.ActionGet); err != nil {
			writeErrResponse(w, err, http.StatusForbidden)
			return
		}
	}

	repositories, err := s.Store.ListGitRepositories(r.Context(), &types.ListGitRepositoriesRequest{
		OwnerID:        ownerID,
		OrganizationID: orgID,
		ProjectID:      projectID,
	})
	if err != nil {
		log.Error().Err(err).Msg("Failed to list git repositories")
		http.Error(w, fmt.Sprintf("Failed to list repositories: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	// Filter by repo type if specified
	if repoType != "" {
		filtered := make([]*types.GitRepository, 0)
		for _, repo := range repositories {
			if string(repo.RepoType) == repoType {
				filtered = append(filtered, repo)
			}
		}
		repositories = filtered
	}

	// Org owners see every repository in their org. Owner-scoped lists are
	// filtered too, so repositories in orgs the caller has left drop out.
	// A project-scoped key is filtered even for an org owner.
	isOrgOwner := orgMembership != nil && orgMembership.Role == types.OrganizationRoleOwner && user.ProjectID == ""
	if !isAdmin(user) && !isOrgOwner && (orgID != "" || projectID == "") {
		repositories = s.filterReadableRepositories(ctx, user, repositories)
	}

	writeResponseWithETag(w, r, redactGitRepositories(repositories))
}

// filterReadableRepositories returns the repositories the user may read.
func (s *HelixAPIServer) filterReadableRepositories(ctx context.Context, user *types.User, repositories []*types.GitRepository) []*types.GitRepository {
	readable := make([]*types.GitRepository, 0, len(repositories))
	for _, repo := range repositories {
		if err := s.authorizeUserToRepository(ctx, user, repo, types.ActionGet); err != nil {
			continue
		}
		readable = append(readable, repo)
	}
	return readable
}

// createSampleRepository creates a sample/demo repository
// @Summary Create sample repository
// @Description Create a sample/demo git repository from available templates
// @Tags samples
// @Accept json
// @Produce json
// @Param request body types.CreateSampleRepositoryRequest true "Sample repository creation request"
// @Success 201 {object} types.GitRepository
// @Failure 400 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router /api/v1/samples/repositories [post]
// @Security BearerAuth
func (s *HelixAPIServer) createSampleRepository(w http.ResponseWriter, r *http.Request) {
	user := getRequestUser(r)

	var request types.CreateSampleRepositoryRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, jsonDecodeErrorMessage(err), http.StatusBadRequest)
		return
	}

	if request.Name == "" {
		http.Error(w, "Repository name is required", http.StatusBadRequest)
		return
	}
	if request.SampleType == "" {
		http.Error(w, "Sample type is required", http.StatusBadRequest)
		return
	}
	if request.OwnerID == "" {
		http.Error(w, "Owner ID is required", http.StatusBadRequest)
		return
	}
	// A repository falls back to its owner's stored credentials, so a caller
	// may only create repositories they own.
	if request.OwnerID != user.ID && !user.Admin {
		http.Error(w, "Owner ID must be the authenticated user", http.StatusForbidden)
		return
	}

	if request.OrganizationID != "" {
		org, err := s.lookupOrg(r.Context(), request.OrganizationID)
		if err != nil {
			writeErrResponse(w, err, http.StatusNotFound)
			return
		}
		request.OrganizationID = org.ID

		_, err = s.authorizeOrgMember(r.Context(), user, request.OrganizationID)
		if err != nil {
			writeErrResponse(w, err, http.StatusForbidden)
			return
		}
	}

	// Set creator credentials for git commits
	// Enterprise ADO deployments reject commits with non-corporate email addresses
	request.CreatorName = user.FullName
	request.CreatorEmail = user.Email

	repository, err := s.gitRepositoryService.CreateSampleRepository(
		r.Context(),
		&request,
	)
	if err != nil {
		log.Error().Err(err).Str("sample_type", request.SampleType).Msg("Failed to create sample repository")
		http.Error(w, fmt.Sprintf("Failed to create sample repository: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(redactGitRepository(repository))
}

// getGitRepositoryCloneCommand returns the git clone command for a repository
// @Summary Get clone command
// @Description Get the git clone command for a repository with authentication
// @Tags git-repositories
// @Produce json
// @Param id path string true "Repository ID"
// @Param target_dir query string false "Target directory for clone"
// @Success 200 {object} CloneCommandResponse
// @Failure 404 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router /api/v1/git/repositories/{id}/clone-command [get]
// @Security BearerAuth
func (apiServer *HelixAPIServer) getGitRepositoryCloneCommand(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	repoID := vars["id"]
	if repoID == "" {
		http.Error(w, "Repository ID is required", http.StatusBadRequest)
		return
	}

	user := getRequestUser(r)
	targetDir := r.URL.Query().Get("target_dir")

	// Verify repository exists
	repository, err := apiServer.gitRepositoryService.GetRepository(r.Context(), repoID)
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Msg("Repository not found for clone command")
		writeStoreLookupError(w, err, "repository")
		return
	}

	if err := apiServer.authorizeUserToRepository(r.Context(), user, repository, types.ActionGet); err != nil {
		writeRepositoryAuthzError(w, err)
		return
	}

	cloneCommand := apiServer.gitRepositoryService.GetCloneCommand(repoID, targetDir)

	response := CloneCommandResponse{
		RepositoryID: repoID,
		CloneURL:     repository.CloneURL,
		CloneCommand: cloneCommand,
		TargetDir:    targetDir,
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

// initializeSampleRepositories creates multiple sample repositories
// @Summary Initialize sample repositories
// @Description Create multiple sample repositories for development/testing
// @Tags samples
// @Accept json
// @Produce json
// @Param request body InitializeSampleRepositoriesRequest true "Initialize samples request"
// @Success 201 {object} InitializeSampleRepositoriesResponse
// @Failure 400 {object} types.APIError
// @Failure 401 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router /api/v1/samples/initialize [post]
// @Security BearerAuth
func (apiServer *HelixAPIServer) initializeSampleRepositories(w http.ResponseWriter, r *http.Request) {
	user := getRequestUser(r)

	var request InitializeSampleRepositoriesRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, jsonDecodeErrorMessage(err), http.StatusBadRequest)
		return
	}

	if request.OwnerID == "" {
		http.Error(w, "Owner ID is required", http.StatusBadRequest)
		return
	}
	// A repository falls back to its owner's stored credentials, so a caller
	// may only create repositories they own.
	if request.OwnerID != user.ID && !user.Admin {
		http.Error(w, "Owner ID must be the authenticated user", http.StatusForbidden)
		return
	}

	if request.OrganizationID != "" {
		org, err := apiServer.lookupOrg(r.Context(), request.OrganizationID)
		if err != nil {
			writeErrResponse(w, err, http.StatusNotFound)
			return
		}
		request.OrganizationID = org.ID

		_, err = apiServer.authorizeOrgMember(r.Context(), user, request.OrganizationID)
		if err != nil {
			writeErrResponse(w, err, http.StatusForbidden)
			return
		}
	}

	sampleTypes := []struct {
		Name        string
		Description string
		SampleType  string
	}{
		{
			Name:        "Node.js Todo App",
			Description: "A simple todo application built with Node.js and Express",
			SampleType:  "nodejs-todo",
		},
		{
			Name:        "Python API Service",
			Description: "A FastAPI microservice with PostgreSQL integration",
			SampleType:  "python-api",
		},
		{
			Name:        "React Dashboard",
			Description: "A modern admin dashboard built with React and Material-UI",
			SampleType:  "react-dashboard",
		},
	}

	var createdRepositories []*types.GitRepository
	var errors []string

	for _, sample := range sampleTypes {
		// Skip if this sample type is disabled
		if len(request.SampleTypes) > 0 {
			found := false
			for _, enabledType := range request.SampleTypes {
				if enabledType == sample.SampleType {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}

		repository, err := apiServer.gitRepositoryService.CreateSampleRepository(
			r.Context(),
			&types.CreateSampleRepositoryRequest{
				Name:           sample.Name,
				Description:    sample.Description,
				OwnerID:        request.OwnerID,
				OrganizationID: request.OrganizationID,
				SampleType:     sample.SampleType,
				CreatorName:    user.FullName,
				CreatorEmail:   user.Email,
			},
		)
		if err != nil {
			log.Error().Err(err).Str("sample_type", sample.SampleType).Msg("Failed to create sample repository")
			errors = append(errors, fmt.Sprintf("Failed to create %s: %s", sample.Name, err.Error()))
		} else {
			createdRepositories = append(createdRepositories, repository)
		}
	}

	response := InitializeSampleRepositoriesResponse{
		CreatedRepositories: redactGitRepositories(createdRepositories),
		CreatedCount:        len(createdRepositories),
		Errors:              errors,
		Success:             len(errors) == 0,
	}

	statusCode := http.StatusOK
	if len(errors) > 0 && len(createdRepositories) == 0 {
		statusCode = http.StatusInternalServerError
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	json.NewEncoder(w).Encode(response)
}

// getSampleTypes returns available sample repository types
// @Summary Get sample repository types
// @Description Get list of available sample repository types and templates
// @Tags specs
// @Produce json
// @Success 200 {object} SampleTypesResponse
// @Router /api/v1/specs/sample-types [get]
// @Security BearerAuth
func (apiServer *HelixAPIServer) getSampleTypes(w http.ResponseWriter, r *http.Request) {
	sampleTypes := []SampleType{
		{
			ID:          "nodejs-todo",
			Name:        "Node.js Todo App",
			Description: "A simple todo application built with Node.js and Express",
			TechStack:   []string{"javascript", "nodejs", "express", "mongodb"},
		},
		{
			ID:          "python-api",
			Name:        "Python API Service",
			Description: "A FastAPI microservice with PostgreSQL integration",
			TechStack:   []string{"python", "fastapi", "postgresql", "sqlalchemy"},
		},
		{
			ID:          "react-dashboard",
			Name:        "React Dashboard",
			Description: "A modern admin dashboard built with React and Material-UI",
			TechStack:   []string{"javascript", "react", "typescript", "material-ui"},
		},
		{
			ID:          "linkedin-outreach",
			Name:        "LinkedIn Outreach Campaign",
			Description: "Multi-session campaign to reach out to 100 prospects using LinkedIn skill",
			TechStack:   []string{"business", "linkedin", "crm", "automation"},
		},
		{
			ID:          "helix-blog-posts",
			Name:        "Helix Technical Blog Posts",
			Description: "Write 10 blog posts about Helix system by analyzing the actual codebase",
			TechStack:   []string{"documentation", "git", "markdown", "technical-writing"},
		},
		{
			ID:          "jupyter-financial-analysis",
			Name:        "Jupyter Financial Analysis",
			Description: "Financial data analysis using Jupyter notebooks with S&P 500 data and trading signals",
			TechStack:   []string{"python", "jupyter", "pandas", "numpy", "finance", "data-analysis"},
		},
		{
			ID:          "data-platform-api-migration",
			Name:        "Data Platform API Migration Suite",
			Description: "Migrate data pipeline APIs from legacy infrastructure to modern data platform",
			TechStack:   []string{"python", "fastapi", "airflow", "pandas", "sqlalchemy", "pydantic"},
		},
		{
			ID:          "portfolio-management-dotnet",
			Name:        "Portfolio Management System (.NET)",
			Description: "Production-grade portfolio management and trade execution system",
			TechStack:   []string{"csharp", "dotnet", "entity-framework", "messaging", "xunit", "signalr"},
		},
		{
			ID:          "research-analysis-toolkit",
			Name:        "Research Analysis Toolkit (PyForest)",
			Description: "Financial research notebooks for backtesting and portfolio optimization",
			TechStack:   []string{"python", "jupyter", "pandas", "numpy", "pyforest", "backtesting"},
		},
		{
			ID:          "data-validation-toolkit",
			Name:        "Data Validation Toolkit",
			Description: "Compare data structures and validate migrations with quality reports",
			TechStack:   []string{"python", "jupyter", "pandas", "great-expectations", "data-quality"},
		},
		{
			ID:          "angular-analytics-dashboard",
			Name:        "Multi-Tenant Analytics Dashboard",
			Description: "Multi-tenant analytics dashboard with RBAC and real-time updates",
			TechStack:   []string{"angular", "typescript", "rxjs", "ngrx", "primeng", "chartjs"},
		},
		{
			ID:          "angular-version-migration",
			Name:        "Angular Version Migration (15 → 18)",
			Description: "Migrate Angular 15 app to Angular 18 with standalone components",
			TechStack:   []string{"angular", "typescript", "migration", "refactoring"},
		},
		{
			ID:          "cobol-modernization",
			Name:        "Legacy COBOL Modernization",
			Description: "Analyze COBOL code, write specs, and implement in modern language",
			TechStack:   []string{"cobol", "legacy", "python", "modernization", "spec-writing"},
		},
	}

	response := SampleTypesResponse{
		SampleTypes: sampleTypes,
		Count:       len(sampleTypes),
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

// Request/Response types for API documentation

// SampleType represents a sample repository type
type SampleType struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	TechStack   []string `json:"tech_stack"`
}

// SampleTypesResponse represents the response for sample types
type SampleTypesResponse struct {
	SampleTypes []SampleType `json:"sample_types"`
	Count       int          `json:"count"`
}

// CloneCommandResponse represents the response for clone command request
type CloneCommandResponse struct {
	RepositoryID string `json:"repository_id"`
	CloneURL     string `json:"clone_url"`
	CloneCommand string `json:"clone_command"`
	TargetDir    string `json:"target_dir,omitempty"`
}

// InitializeSampleRepositoriesRequest represents a request to initialize sample repositories
type InitializeSampleRepositoriesRequest struct {
	OwnerID        string   `json:"owner_id"`
	OrganizationID string   `json:"organization_id"`
	SampleTypes    []string `json:"sample_types,omitempty"` // If empty, creates all samples
}

// InitializeSampleRepositoriesResponse represents the response for initializing sample repositories
type InitializeSampleRepositoriesResponse struct {
	CreatedRepositories []*types.GitRepository `json:"created_repositories"`
	CreatedCount        int                    `json:"created_count"`
	Errors              []string               `json:"errors,omitempty"`
	Success             bool                   `json:"success"`
}

// browseGitRepositoryTree browses files and directories at a path
// @Summary Browse repository tree
// @Description Get list of files and directories at a specific path in a repository
// @ID browseGitRepositoryTree
// @Tags git-repositories
// @Produce json
// @Param id path string true "Repository ID"
// @Param path query string false "Path to browse (default: root)"
// @Param branch query string false "Branch to browse (default: HEAD)"
// @Success 200 {object} types.GitRepositoryTreeResponse
// @Failure 404 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router /api/v1/git/repositories/{id}/tree [get]
// @Security BearerAuth
func (apiServer *HelixAPIServer) browseGitRepositoryTree(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	repoID := vars["id"]
	if repoID == "" {
		http.Error(w, "Repository ID is required", http.StatusBadRequest)
		return
	}

	user := getRequestUser(r)
	path := r.URL.Query().Get("path")
	if path == "" {
		path = "."
	}

	// Get repository first to determine branch and check if external
	repository, err := apiServer.gitRepositoryService.GetRepository(r.Context(), repoID)
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to get repository")
		http.Error(w, fmt.Sprintf("Failed to get repository: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	if err := apiServer.authorizeUserToRepository(r.Context(), user, repository, types.ActionGet); err != nil {
		writeRepositoryAuthzError(w, err)
		return
	}

	branch := r.URL.Query().Get("branch")
	if branch == "" {
		branch = repository.DefaultBranch
		if branch == "" {
			branch = "main"
		}
	}

	// For external repos, sync from upstream before reading
	var entries []types.TreeEntry
	err = apiServer.gitRepositoryService.WithExternalRepoRead(r.Context(), repository, func() error {
		var browseErr error
		entries, browseErr = apiServer.gitRepositoryService.BrowseTree(r.Context(), repoID, path, branch)
		return browseErr
	})
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Str("path", path).Str("branch", branch).Msg("Failed to browse repository tree")
		http.Error(w, fmt.Sprintf("Failed to browse repository: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	response := &types.GitRepositoryTreeResponse{
		Path:    path,
		Entries: entries,
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

// listGitRepositoryBranches lists all branches in a repository
// @Summary List repository branches
// @Description Get list of all branches in a repository
// @ID listGitRepositoryBranches
// @Tags git-repositories
// @Produce json
// @Param id path string true "Repository ID"
// @Success 200 {array} string
// @Failure 404 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router /api/v1/git/repositories/{id}/branches [get]
// @Security BearerAuth
func (apiServer *HelixAPIServer) listGitRepositoryBranches(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	repoID := vars["id"]
	if repoID == "" {
		http.Error(w, "Repository ID is required", http.StatusBadRequest)
		return
	}

	user := getRequestUser(r)
	// Get repository to check if external
	repository, err := apiServer.gitRepositoryService.GetRepository(r.Context(), repoID)
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to get repository")
		http.Error(w, fmt.Sprintf("Failed to get repository: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	if err := apiServer.authorizeUserToRepository(r.Context(), user, repository, types.ActionGet); err != nil {
		writeRepositoryAuthzError(w, err)
		return
	}

	// For external repos, sync from upstream before reading
	var branches []string
	var mergedHeads map[string]struct{}
	defaultBranch := repository.DefaultBranch
	if defaultBranch == "" {
		defaultBranch = "main"
	}
	err = apiServer.gitRepositoryService.WithExternalRepoRead(r.Context(), repository, func() error {
		var listErr error
		branches, listErr = apiServer.gitRepositoryService.ListBranches(r.Context(), repoID)
		if listErr != nil {
			return listErr
		}
		mergedHeads, listErr = services.GetMergeParentSHAs(r.Context(), repository.LocalPath, defaultBranch)
		return listErr
	})
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to list repository branches")
		http.Error(w, fmt.Sprintf("Failed to list branches: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	activeBranches, err := filterActiveBranches(branches, defaultBranch, mergedHeads, func(branch string) (string, error) {
		return apiServer.gitRepositoryService.GetLocalBranchSHA(r.Context(), repoID, branch)
	})
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to resolve branch tip")
		http.Error(w, fmt.Sprintf("Failed to determine active branches: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(activeBranches)
}

func branchTipWasMerged(branchSHA string, mergedHeads map[string]struct{}) bool {
	_, merged := mergedHeads[branchSHA]
	return merged
}

func filterActiveBranches(branches []string, defaultBranch string, mergedHeads map[string]struct{}, resolveSHA func(string) (string, error)) ([]string, error) {
	activeBranches := make([]string, 0, len(branches))
	for _, branch := range branches {
		if branch == defaultBranch || branch == "helix-specs" {
			continue
		}
		branchSHA, err := resolveSHA(branch)
		if err != nil {
			return nil, fmt.Errorf("resolve branch %s: %w", branch, err)
		}
		if !branchTipWasMerged(branchSHA, mergedHeads) {
			activeBranches = append(activeBranches, branch)
		}
	}
	return activeBranches, nil
}

// getGitRepositoryFile gets the contents of a file
// @Summary Get file contents
// @Description Get the contents of a file at a specific path in a repository
// @ID getGitRepositoryFile
// @Tags git-repositories
// @Produce json
// @Param id path string true "Repository ID"
// @Param path query string true "File path"
// @Param branch query string false "Branch name (defaults to HEAD if not specified)"
// @Success 200 {object} types.GitRepositoryFileResponse
// @Failure 404 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router /api/v1/git/repositories/{id}/contents [get]
// @Security BearerAuth
func (apiServer *HelixAPIServer) getGitRepositoryFileContents(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	repoID := vars["id"]
	if repoID == "" {
		http.Error(w, "Repository ID is required", http.StatusBadRequest)
		return
	}

	user := getRequestUser(r)
	path := r.URL.Query().Get("path")
	if path == "" {
		http.Error(w, "File path is required", http.StatusBadRequest)
		return
	}

	// Get repository first to determine branch and check if external
	repository, err := apiServer.gitRepositoryService.GetRepository(r.Context(), repoID)
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to get repository")
		http.Error(w, fmt.Sprintf("Failed to get repository: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	if err := apiServer.authorizeUserToRepository(r.Context(), user, repository, types.ActionGet); err != nil {
		writeRepositoryAuthzError(w, err)
		return
	}

	branch := r.URL.Query().Get("branch")
	if branch == "" {
		branch = repository.DefaultBranch
		if branch == "" {
			branch = "main"
		}
	}

	// For external repos, sync from upstream before reading
	var content string
	err = apiServer.gitRepositoryService.WithExternalRepoRead(r.Context(), repository, func() error {
		var readErr error
		content, readErr = apiServer.gitRepositoryService.GetFileContents(r.Context(), repoID, path, branch)
		return readErr
	})
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Str("path", path).Str("branch", branch).Msg("Failed to get file contents")
		http.Error(w, fmt.Sprintf("Failed to get file contents: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	response := &types.GitRepositoryFileResponse{
		Path:    path,
		Content: content,
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

// createOrUpdateGitRepositoryFileContents creates or updates a file in a repository
// @Summary Create or update file contents
// @Description Create or update the contents of a file in a repository
// @ID createOrUpdateGitRepositoryFileContents
// @Tags git-repositories
// @Accept json
// @Produce json
// @Param id path string true "Repository ID"
// @Param request body types.UpdateGitRepositoryFileContentsRequest true "Update file contents request"
// @Success 200 {object} types.GitRepositoryFileResponse
// @Failure 404 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router /api/v1/git/repositories/{id}/contents [put]
// @Security BearerAuth
func (s *HelixAPIServer) createOrUpdateGitRepositoryFileContents(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	repoID := vars["id"]
	if repoID == "" {
		http.Error(w, "Repository ID is required", http.StatusBadRequest)
		return
	}

	user := getRequestUser(r)

	var request types.UpdateGitRepositoryFileContentsRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, jsonDecodeErrorMessage(err), http.StatusBadRequest)
		return
	}

	// Get existing one
	existing, err := s.gitRepositoryService.GetRepository(r.Context(), repoID)
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to get existing git repository")
		http.Error(w, fmt.Sprintf("Failed to get existing repository: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	if err := s.authorizeUserToRepository(r.Context(), user, existing, types.ActionUpdate); err != nil {
		writeRepositoryAuthzError(w, err)
		return
	}

	if request.Path == "" {
		http.Error(w, "File path is required", http.StatusBadRequest)
		return
	}
	request.Path, err = services.CleanRepoFilePath(request.Path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if request.Branch == "" {
		request.Branch = existing.DefaultBranch
	}

	if request.Branch == "" {
		writeErrResponse(w, system.NewHTTPError400("either specify a branch or set the default branch for the repository"), http.StatusBadRequest)
		return
	}
	if err := types.ValidateGitBranchName(request.Branch); err != nil {
		writeErrResponse(w, system.NewHTTPError400(err.Error()), http.StatusBadRequest)
		return
	}

	if err := s.authorizeAgentRepositoryWrite(r.Context(), user, repoID, request.Branch, request.Path); err != nil {
		writeHTTPStatusError(w, err)
		return
	}

	if request.Message == "" {
		request.Message = fmt.Sprintf("Update %s", request.Path)
	}

	authorName := request.Author
	authorEmail := request.Email

	if authorName == "" {
		authorName = user.GitAuthorName()
	}

	if authorEmail == "" {
		authorEmail = user.GitAuthorEmail()
	}

	content := []byte(request.Content)
	if request.Content != "" {
		decoded, err := base64.StdEncoding.DecodeString(request.Content)
		if err != nil {
			log.Warn().Err(err).Msg("Failed to decode base64 content, treating as plain text")
		} else {
			content = decoded
		}
	}

	// WithExternalRepoWrite applies the branch's configured mirror semantics.
	var commitHash string
	err = s.gitRepositoryService.WithExternalRepoWrite(
		r.Context(),
		existing,
		services.ExternalRepoWriteOptions{
			Branch:          request.Branch,
			FailOnSyncError: true,
			FailOnPushError: true,
		},
		func() error {
			var writeErr error
			commitHash, writeErr = s.gitRepositoryService.CreateOrUpdateFileContents(
				r.Context(),
				repoID,
				request.Path,
				request.Branch,
				content,
				request.Message,
				authorName,
				authorEmail,
			)
			return writeErr
		},
	)
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Str("path", request.Path).Msg("Failed to create/update file")
		switch {
		case errors.Is(err, services.ErrRepoPathBlocked), errors.Is(err, services.ErrInvalidBranchName):
			http.Error(w, err.Error(), http.StatusBadRequest)
		case errors.Is(err, services.ErrBranchMoved), strings.Contains(err.Error(), "sync from upstream"):
			http.Error(w, err.Error(), http.StatusConflict)
		default:
			http.Error(w, fmt.Sprintf("Failed to create/update file: %s", err.Error()), http.StatusInternalServerError)
		}
		return
	}

	response := &types.GitRepositoryFileResponse{
		Path:    request.Path,
		Content: commitHash,
	}

	writeResponse(w, response, http.StatusOK)
}

// syncAllBranches syncs all branches from the upstream remote repository
// @Summary Sync all branches from upstream
// @Description Syncs all branches from the upstream remote repository to the local repository
// @ID syncAllBranches
// @Tags git-repositories
// @Produce json
// @Param id path string true "Repository ID"
// @Param force query bool false "Force sync (default: false)"
// @Success 200 {object} types.SyncAllResponse
// @Failure 400 {object} types.APIError
// @Failure 404 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router /api/v1/git/repositories/{id}/sync-all [post]
// @Security BearerAuth
func (s *HelixAPIServer) syncAllBranches(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	repoID := vars["id"]
	if repoID == "" {
		http.Error(w, "Repository ID is required", http.StatusBadRequest)
		return
	}

	user := getRequestUser(r)

	existing, err := s.gitRepositoryService.GetRepository(r.Context(), repoID)
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to get existing git repository")
		http.Error(w, fmt.Sprintf("Failed to get existing repository: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	if err := s.authorizeUserToRepository(r.Context(), user, existing, types.ActionUpdate); err != nil {
		writeRepositoryAuthzError(w, err)
		return
	}

	if existing.ExternalURL == "" {
		writeErrResponse(w, system.NewHTTPError400("repository is not connected to an upstream"), http.StatusBadRequest)
		return
	}

	force := r.URL.Query().Get("force") == "true"

	// Acquire repo lock to serialize git operations and prevent race conditions
	// with concurrent pushes or other syncs.
	err = s.gitRepositoryService.WithRepoLock(repoID, func() error {
		return s.gitRepositoryService.SyncAllBranches(r.Context(), repoID, force)
	})
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Bool("force", force).Msg("Failed to sync all branches from remote")
		http.Error(w, fmt.Sprintf("Failed to sync from upstream: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	response := types.SyncAllResponse{
		RepositoryID: repoID,
		Success:      true,
		Message:      "Successfully synced all branches from upstream",
	}

	writeResponse(w, response, http.StatusOK)
}

// pullFromRemote pulls latest commits from the remote repository
// @Summary Pull from remote repository
// @Description Pulls latest commits from remote repository
// @ID pullFromRemote
// @Tags git-repositories
// @Produce json
// @Param id path string true "Repository ID"
// @Param force query bool true "Force pull (default: false)"
// @Param branch query string false "Branch name (required)"
// @Success 200 {object} types.PullResponse
// @Failure 400 {object} types.APIError
// @Failure 404 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router /api/v1/git/repositories/{id}/pull [post]
// @Security BearerAuth
func (s *HelixAPIServer) pullFromRemote(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	repoID := vars["id"]
	if repoID == "" {
		http.Error(w, "Repository ID is required", http.StatusBadRequest)
		return
	}

	user := getRequestUser(r)

	existing, err := s.gitRepositoryService.GetRepository(r.Context(), repoID)
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to get existing git repository")
		http.Error(w, fmt.Sprintf("Failed to get existing repository: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	if err := s.authorizeUserToRepository(r.Context(), user, existing, types.ActionUpdate); err != nil {
		writeRepositoryAuthzError(w, err)
		return
	}

	branchName := r.URL.Query().Get("branch")
	if branchName == "" {
		writeErrResponse(w, system.NewHTTPError400("branch name is required"), http.StatusBadRequest)
		return
	}
	if err := types.ValidateGitBranchName(branchName); err != nil {
		writeErrResponse(w, system.NewHTTPError400(err.Error()), http.StatusBadRequest)
		return
	}

	force := r.URL.Query().Get("force") == "true"

	err = s.gitRepositoryService.PullFromRemote(r.Context(), repoID, branchName, force)
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Str("branch", branchName).Bool("force", force).Msg("Failed to pull from remote")
		http.Error(w, fmt.Sprintf("Failed to pull from remote: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	response := types.PullResponse{
		RepositoryID: repoID,
		Branch:       branchName,
		Success:      true,
		Message:      "Successfully pulled from remote",
	}

	writeResponse(w, response, http.StatusOK)
}

// pushToRemote pushes the local branch to the remote repository
// @Summary Push to remote repository
// @Description Pushes the local branch to the remote repository
// @ID pushToRemote
// @Tags git-repositories
// @Produce json
// @Param id path string true "Repository ID"
// @Param branch query string true "Branch name"
// @Success 200 {object} types.PushResponse
// @Failure 400 {object} types.APIError
// @Failure 404 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router /api/v1/git/repositories/{id}/push [post]
// @Security BearerAuth
func (s *HelixAPIServer) pushToRemote(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	repoID := vars["id"]
	if repoID == "" {
		http.Error(w, "Repository ID is required", http.StatusBadRequest)
		return
	}

	user := getRequestUser(r)

	existing, err := s.gitRepositoryService.GetRepository(r.Context(), repoID)
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to get existing git repository")
		http.Error(w, fmt.Sprintf("Failed to get existing repository: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	if err := s.authorizeUserToRepository(r.Context(), user, existing, types.ActionUpdate); err != nil {
		writeRepositoryAuthzError(w, err)
		return
	}

	branchName := r.URL.Query().Get("branch")
	if branchName == "" {
		writeErrResponse(w, system.NewHTTPError400("branch name is required"), http.StatusBadRequest)
		return
	}
	if err := types.ValidateGitBranchName(branchName); err != nil {
		writeErrResponse(w, system.NewHTTPError400(err.Error()), http.StatusBadRequest)
		return
	}

	// Acquire repo lock to serialize git operations and prevent race conditions.
	err = s.gitRepositoryService.WithRepoLock(repoID, func() error {
		return s.gitRepositoryService.PushBranchToRemote(r.Context(), repoID, branchName, true)
	})
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Str("branch", branchName).Msg("Failed to push to remote")
		http.Error(w, fmt.Sprintf("Failed to push to remote: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	response := types.PushResponse{
		RepositoryID: repoID,
		Branch:       branchName,
		Success:      true,
		Message:      "Successfully pushed to remote",
	}

	writeResponse(w, response, http.StatusOK)
}

// pushPullGitRepository pulls latest commits and pushes local commits to the remote repository
// @Summary Push and pull repository
// @Description Pulls latest commits from remote and pushes local commits. Automatically merges if needed.
// @ID pushPullGitRepository
// @Tags git-repositories
// @Produce json
// @Param id path string true "Repository ID"
// @Param branch query string false "Branch name (defaults to repository default branch)"
// @Success 200 {object} PushPullResponse
// @Failure 400 {object} types.APIError
// @Failure 404 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router /api/v1/git/repositories/{id}/push-pull [post]
// @Security BearerAuth
func (s *HelixAPIServer) pushPullGitRepository(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	repoID := vars["id"]
	if repoID == "" {
		http.Error(w, "Repository ID is required", http.StatusBadRequest)
		return
	}

	user := getRequestUser(r)

	existing, err := s.gitRepositoryService.GetRepository(r.Context(), repoID)
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to get existing git repository")
		http.Error(w, fmt.Sprintf("Failed to get existing repository: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	if err := s.authorizeUserToRepository(r.Context(), user, existing, types.ActionUpdate); err != nil {
		writeRepositoryAuthzError(w, err)
		return
	}

	branchName := r.URL.Query().Get("branch")
	if branchName == "" {
		branchName = existing.DefaultBranch
		if branchName == "" {
			writeErrResponse(w, system.NewHTTPError400("repository has no default branch"), http.StatusBadRequest)
			return
		}
	} else if err := types.ValidateGitBranchName(branchName); err != nil {
		writeErrResponse(w, system.NewHTTPError400(err.Error()), http.StatusBadRequest)
		return
	}

	force := r.URL.Query().Get("force") == "true"

	err = s.gitRepositoryService.PushPullRequest(r.Context(), repoID, branchName, force)
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Str("branch", branchName).Bool("force", force).Msg("Failed to push/pull repository")
		http.Error(w, fmt.Sprintf("Failed to push/pull repository: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	response := PushPullResponse{
		RepositoryID: repoID,
		Branch:       branchName,
		Success:      true,
		Message:      "Successfully pulled and pushed repository",
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

// PushPullResponse represents the response for push/pull request
type PushPullResponse struct {
	RepositoryID string `json:"repository_id"`
	Branch       string `json:"branch"`
	Success      bool   `json:"success"`
	Message      string `json:"message"`
}

// listGitRepositoryCommits lists all commits in a repository
// @Summary List repository commits
// @Description List all commits in a repository
// @ID listGitRepositoryCommits
// @Tags git-repositories
// @Produce json
// @Param id path string true "Repository ID"
// @Param branch query string false "Branch name (defaults to repository default branch)"
// @Param since query string false "Filter commits since this date (RFC3339 format)"
// @Param until query string false "Filter commits until this date (RFC3339 format)"
// @Param per_page query int false "Number of commits per page (default: 30)"
// @Param page query int false "Page number (default: 1)"
// @Success 200 {object} types.ListCommitsResponse
// @Failure 400 {object} types.APIError
// @Failure 404 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router /api/v1/git/repositories/{id}/commits [get]
// @Security BearerAuth
func (s *HelixAPIServer) listGitRepositoryCommits(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	repoID := vars["id"]
	if repoID == "" {
		http.Error(w, "Repository ID is required", http.StatusBadRequest)
		return
	}

	user := getRequestUser(r)

	repository, err := s.gitRepositoryService.GetRepository(r.Context(), repoID)
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to get git repository")
		writeStoreLookupError(w, err, "repository")
		return
	}

	if err := s.authorizeUserToRepository(r.Context(), user, repository, types.ActionGet); err != nil {
		writeRepositoryAuthzError(w, err)
		return
	}

	branch := r.URL.Query().Get("branch")
	since := r.URL.Query().Get("since")
	until := r.URL.Query().Get("until")

	perPage := 0
	if perPageStr := r.URL.Query().Get("per_page"); perPageStr != "" {
		if parsed, err := strconv.Atoi(perPageStr); err == nil && parsed > 0 {
			perPage = parsed
		}
	}

	page := 0
	if pageStr := r.URL.Query().Get("page"); pageStr != "" {
		if parsed, err := strconv.Atoi(pageStr); err == nil && parsed > 0 {
			page = parsed
		}
	}

	req := &types.ListCommitsRequest{
		RepoID:  repoID,
		Branch:  branch,
		Since:   since,
		Until:   until,
		PerPage: perPage,
		Page:    page,
	}

	response, err := s.gitRepositoryService.ListCommits(r.Context(), req)
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to list repository commits")
		http.Error(w, fmt.Sprintf("Failed to list commits: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	// Get external repo status
	if repository.ExternalURL != "" {
		externalStatus, err := s.gitRepositoryService.GetExternalRepoStatus(r.Context(), repoID, branch)
		if err != nil {
			log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to get external repo status")
		} else {
			response.ExternalStatus = *externalStatus
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

// createGitRepositoryBranch creates a new branch in the repository
// @Summary Create branch
// @Description Create a new branch in a repository
// @ID createGitRepositoryBranch
// @Tags git-repositories
// @Accept json
// @Produce json
// @Param id path string true "Repository ID"
// @Param request body types.CreateBranchRequest true "Create branch request"
// @Success 200 {object} types.CreateBranchResponse
// @Failure 400 {object} types.APIError
// @Failure 404 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router /api/v1/git/repositories/{id}/branches [post]
// @Security BearerAuth
func (s *HelixAPIServer) createGitRepositoryBranch(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	repoID := vars["id"]
	if repoID == "" {
		http.Error(w, "Repository ID is required", http.StatusBadRequest)
		return
	}

	user := getRequestUser(r)

	repository, err := s.gitRepositoryService.GetRepository(r.Context(), repoID)
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to get git repository")
		writeStoreLookupError(w, err, "repository")
		return
	}

	if err := s.authorizeUserToRepository(r.Context(), user, repository, types.ActionUpdate); err != nil {
		writeRepositoryAuthzError(w, err)
		return
	}

	var request types.CreateBranchRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, jsonDecodeErrorMessage(err), http.StatusBadRequest)
		return
	}

	if request.BranchName == "" {
		http.Error(w, "Branch name is required", http.StatusBadRequest)
		return
	}
	if err := types.ValidateGitBranchName(request.BranchName); err != nil {
		writeErrResponse(w, system.NewHTTPError400(err.Error()), http.StatusBadRequest)
		return
	}
	if err := s.authorizeAgentRepositoryWrite(r.Context(), user, repoID, request.BranchName, ""); err != nil {
		writeHTTPStatusError(w, err)
		return
	}

	baseBranch := request.BaseBranch
	if baseBranch == "" {
		baseBranch = repository.DefaultBranch
		if baseBranch == "" {
			baseBranch = "main"
		}
	}

	// Use WithExternalRepoWrite to sync, create branch, and push for external repos
	writeErr := s.gitRepositoryService.WithExternalRepoWrite(
		r.Context(),
		repository,
		services.ExternalRepoWriteOptions{
			Branch:          request.BranchName,
			FailOnSyncError: true,
			FailOnPushError: true,
		},
		func() error {
			return s.gitRepositoryService.CreateBranch(r.Context(), repoID, request.BranchName, baseBranch)
		},
	)
	if writeErr != nil {
		log.Error().Err(writeErr).Str("repo_id", repoID).Str("branch", request.BranchName).Msg("Failed to create branch")
		http.Error(w, fmt.Sprintf("Failed to create branch: %s", writeErr.Error()), http.StatusInternalServerError)
		return
	}

	response := &types.CreateBranchResponse{
		RepositoryID: repoID,
		BranchName:   request.BranchName,
		BaseBranch:   baseBranch,
		Message:      "Branch created successfully",
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

// listGitRepositoryPullRequests lists all pull requests in a repository
// @Summary List pull requests
// @Description List all pull requests in a repository
// @ID listGitRepositoryPullRequests
// @Tags git-repositories
// @Produce json
// @Param id path string true "Repository ID"
// @Success 200 {array} types.PullRequest
// @Failure 400 {object} types.APIError
// @Failure 404 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router /api/v1/git/repositories/{id}/pull-requests [get]
// @Security BearerAuth
func (s *HelixAPIServer) listGitRepositoryPullRequests(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	repoID := vars["id"]
	if repoID == "" {
		http.Error(w, "Repository ID is required", http.StatusBadRequest)
		return
	}

	user := getRequestUser(r)

	repository, err := s.gitRepositoryService.GetRepository(r.Context(), repoID)
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to get git repository")
		writeStoreLookupError(w, err, "repository")
		return
	}

	if err := s.authorizeUserToRepository(r.Context(), user, repository, types.ActionGet); err != nil {
		writeRepositoryAuthzError(w, err)
		return
	}

	pullRequests, err := s.gitRepositoryService.ListPullRequests(r.Context(), repoID)
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to list pull requests")
		http.Error(w, fmt.Sprintf("Failed to list pull requests: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(pullRequests)
}

// createGitRepositoryPullRequest creates a new pull request in a repository
// @Summary Create pull request
// @Description Create a new pull request in a repository. Changes must be committed and pushed to the branch first.
// @ID createGitRepositoryPullRequest
// @Tags git-repositories
// @Accept json
// @Produce json
// @Param id path string true "Repository ID"
// @Param request body types.CreatePullRequestRequest true "Create pull request request"
// @Success 201 {object} types.CreatePullRequestResponse
// @Failure 400 {object} types.APIError
// @Failure 404 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router /api/v1/git/repositories/{id}/pull-requests [post]
// @Security BearerAuth
func (s *HelixAPIServer) createGitRepositoryPullRequest(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	repoID := vars["id"]
	if repoID == "" {
		http.Error(w, "Repository ID is required", http.StatusBadRequest)
		return
	}

	user := getRequestUser(r)

	repository, err := s.gitRepositoryService.GetRepository(r.Context(), repoID)
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to get git repository")
		writeStoreLookupError(w, err, "repository")
		return
	}

	if err := s.authorizeUserToRepository(r.Context(), user, repository, types.ActionUpdate); err != nil {
		writeRepositoryAuthzError(w, err)
		return
	}

	var request types.CreatePullRequestRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, jsonDecodeErrorMessage(err), http.StatusBadRequest)
		return
	}

	if request.Title == "" {
		http.Error(w, "Title is required", http.StatusBadRequest)
		return
	}

	if request.SourceBranch == "" {
		http.Error(w, "Source branch is required", http.StatusBadRequest)
		return
	}

	if request.TargetBranch == "" {
		http.Error(w, "Target branch is required", http.StatusBadRequest)
		return
	}

	// Opening the PR pushes the source branch upstream.
	if err := s.authorizeAgentRepositoryWrite(r.Context(), user, repoID, request.SourceBranch, ""); err != nil {
		writeHTTPStatusError(w, err)
		return
	}

	// Acquire repo lock to serialize git operations and prevent race conditions.
	// Both push and PR creation should happen atomically.
	var prID string
	err = s.gitRepositoryService.WithRepoLock(repoID, func() error {
		if pushErr := s.gitRepositoryService.PushBranchToRemote(r.Context(), repoID, request.SourceBranch, false, user.ID); pushErr != nil {
			log.Error().Err(pushErr).
				Str("repo_id", repoID).
				Str("branch", request.SourceBranch).
				Msg("Failed to push branch to remote")
			return fmt.Errorf("failed to push branch to remote: %w", pushErr)
		}

		var prErr error
		prID, prErr = s.gitRepositoryService.CreatePullRequest(r.Context(), repoID, request.Title, request.Description, request.SourceBranch, request.TargetBranch, user.ID)
		return prErr
	})
	if err != nil {
		var oauthErr *services.OAuthRequiredError
		if errors.As(err, &oauthErr) {
			writeResponse(w, map[string]interface{}{
				"error":         "oauth_required",
				"message":       oauthErr.Error(),
				"provider_type": oauthErr.ProviderType,
			}, http.StatusUnprocessableEntity)
			return
		}
		log.Error().Err(err).
			Str("repo_id", repoID).
			Str("title", request.Title).
			Str("description", request.Description).
			Str("source_branch", request.SourceBranch).
			Str("target_branch", request.TargetBranch).
			Msg("Failed to create pull request")
		http.Error(w, fmt.Sprintf("Failed to create pull request: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	response := &types.CreatePullRequestResponse{
		ID:      prID,
		Message: "Pull request created successfully",
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(response)
}

// getOrCreateUserAPIKey retrieves an existing personal API key for the user or creates a new one
// This is used to provide Kodit with credentials to clone local repositories
// Uses Controller.GetAPIKeys which auto-creates a key if none exists
func (s *HelixAPIServer) getOrCreateUserAPIKey(ctx context.Context, user *types.User) (string, error) {
	apiKeys, err := s.Controller.GetAPIKeys(ctx, user)
	if err != nil {
		return "", fmt.Errorf("failed to get API keys: %w", err)
	}

	// Filter for a user-level key rather than an app, organization, project,
	// spec-task, or session-scoped key.
	for _, key := range apiKeys {
		if isPersonalAPIKey(key) {
			return key.Key, nil
		}
	}

	return "", fmt.Errorf("no personal API key found")
}

// browseRemoteRepositories lists repositories from a remote provider using PAT credentials
// @Summary Browse remote repositories
// @Description List repositories from a remote provider (GitHub, GitLab, Azure DevOps) using PAT credentials
// @Tags git-repositories
// @Accept json
// @Produce json
// @Param request body types.BrowseRemoteRepositoriesRequest true "Browse request with credentials"
// @Success 200 {object} types.ListOAuthRepositoriesResponse
// @Failure 400 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router /api/v1/git/browse-remote [post]
// @Security BearerAuth
// isAuthenticationError checks if an error from a git provider API call is an
// authentication/authorization failure (bad token, expired token, missing scopes, etc.)
func isAuthenticationError(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "401") ||
		strings.Contains(msg, "403") ||
		strings.Contains(msg, "bad credentials") ||
		strings.Contains(msg, "unauthorized") ||
		strings.Contains(msg, "authentication") ||
		strings.Contains(msg, "invalid token")
}

func (s *HelixAPIServer) browseRemoteRepositories(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	var request types.BrowseRemoteRepositoriesRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, jsonDecodeErrorMessage(err), http.StatusBadRequest)
		return
	}

	// Validate required fields
	if request.Token == "" {
		http.Error(w, "Token is required", http.StatusBadRequest)
		return
	}

	policy := s.gitProviderURLPolicy()
	httpClient := gitProviderHTTPClient(policy, request.BaseURL)

	var repos []types.RepositoryInfo

	switch request.ProviderType {
	case types.ExternalRepositoryTypeGitHub:
		if request.BaseURL != "" && rejectDisallowedOutboundURL(ctx, w, policy, "base_url", request.BaseURL) {
			return
		}
		ghClient := github.NewClientWithPATBaseURLAndHTTPClient(request.Token, request.BaseURL, httpClient)

		// Validate token scopes before listing repos. Classic PATs with no scopes
		// or missing scopes can still list public repos, but Helix needs write access.
		_, scopes, scopeHeaderPresent, err := ghClient.GetAuthenticatedUserWithScopes(ctx)
		if err != nil {
			if isAuthenticationError(err) {
				http.Error(w, "Invalid GitHub token. Please check your token and try again.", http.StatusBadRequest)
				return
			}
			log.Error().Err(err).Msg("Failed to validate GitHub token")
			http.Error(w, "Failed to validate GitHub token. Please try again.", http.StatusInternalServerError)
			return
		}
		if err := githubPATScopeError(scopes, scopeHeaderPresent); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		if !slices.Contains(scopes, "read:org") {
			log.Warn().Strs("scopes", scopes).Msg("GitHub PAT missing 'read:org' scope — organization repo listing may be incomplete")
		}

		ghRepos, err := ghClient.ListRepositories(ctx)
		if err != nil {
			if isAuthenticationError(err) {
				http.Error(w, "Invalid GitHub token. Please check your token and try again.", http.StatusBadRequest)
				return
			}
			log.Error().Err(err).Msg("Failed to list GitHub repositories")
			http.Error(w, "Failed to list GitHub repositories. Please try again.", http.StatusInternalServerError)
			return
		}

		for _, repo := range ghRepos {
			repos = append(repos, types.RepositoryInfo{
				Name:          repo.GetName(),
				FullName:      repo.GetFullName(),
				CloneURL:      repo.GetCloneURL(),
				HTMLURL:       repo.GetHTMLURL(),
				Description:   repo.GetDescription(),
				Private:       repo.GetPrivate(),
				DefaultBranch: repo.GetDefaultBranch(),
				CanWrite:      github.HasWriteAccess(repo),
			})
		}

	case types.ExternalRepositoryTypeGitLab:
		if request.BaseURL != "" && rejectDisallowedOutboundURL(ctx, w, policy, "base_url", request.BaseURL) {
			return
		}
		glClient, err := gitlab.NewClientWithPATAndHTTPClient(request.BaseURL, request.Token, httpClient)
		if err != nil {
			if isAuthenticationError(err) {
				http.Error(w, "Invalid GitLab token. Please check your token and try again.", http.StatusBadRequest)
				return
			}
			log.Error().Err(err).Msg("Failed to create GitLab client")
			http.Error(w, "Failed to create GitLab client. Please try again.", http.StatusInternalServerError)
			return
		}

		glProjects, err := glClient.ListProjects(ctx)
		if err != nil {
			if isAuthenticationError(err) {
				http.Error(w, "Invalid GitLab token. Please check your token and try again.", http.StatusBadRequest)
				return
			}
			log.Error().Err(err).Msg("Failed to list GitLab projects")
			http.Error(w, "Failed to list GitLab projects. Please try again.", http.StatusInternalServerError)
			return
		}

		for _, project := range glProjects {
			repos = append(repos, types.RepositoryInfo{
				Name:          project.Name,
				FullName:      project.PathWithNamespace,
				CloneURL:      project.HTTPURLToRepo,
				HTMLURL:       project.WebURL,
				Description:   project.Description,
				Private:       project.Visibility != "public",
				DefaultBranch: project.DefaultBranch,
				CanWrite:      true, // GitLab permission introspection not yet wired up; preserve prior behaviour
			})
		}

	case types.ExternalRepositoryTypeADO:
		if request.OrganizationURL == "" {
			http.Error(w, "Organization URL is required for Azure DevOps", http.StatusBadRequest)
			return
		}
		// The ADO SDK builds its own http.Client, so this is a pre-flight
		// check only (no dial-time enforcement).
		if rejectDisallowedOutboundURL(ctx, w, policy, "organization_url", request.OrganizationURL) {
			return
		}

		adoClient := azuredevops.NewAzureDevOpsClient(request.OrganizationURL, request.Token).WithOutboundPolicy(policy)
		adoRepos, err := adoClient.ListRepositories(ctx, "") // Empty string = all projects
		if err != nil {
			if isAuthenticationError(err) {
				http.Error(w, "Invalid Azure DevOps token. Please check your token and try again.", http.StatusBadRequest)
				return
			}
			log.Error().Err(err).Msg("Failed to list Azure DevOps repositories")
			http.Error(w, "Failed to list Azure DevOps repositories. Please try again.", http.StatusInternalServerError)
			return
		}

		for _, repo := range adoRepos {
			name := ""
			fullName := ""
			cloneURL := ""
			htmlURL := ""
			defaultBranch := ""

			if repo.Name != nil {
				name = *repo.Name
			}
			if repo.Project != nil && repo.Project.Name != nil {
				fullName = *repo.Project.Name + "/" + name
			} else {
				fullName = name
			}
			if repo.RemoteUrl != nil {
				cloneURL = *repo.RemoteUrl
				htmlURL = *repo.RemoteUrl
			}
			if repo.DefaultBranch != nil {
				// ADO returns "refs/heads/main", we want just "main"
				defaultBranch = strings.TrimPrefix(*repo.DefaultBranch, "refs/heads/")
			}

			repos = append(repos, types.RepositoryInfo{
				Name:          name,
				FullName:      fullName,
				CloneURL:      cloneURL,
				HTMLURL:       htmlURL,
				Description:   "",   // ADO repos don't have description in the basic response
				Private:       true, // ADO repos are private by default
				DefaultBranch: defaultBranch,
				CanWrite:      true, // ADO permission introspection not yet wired up; preserve prior behaviour
			})
		}

	default:
		http.Error(w, fmt.Sprintf("Unsupported provider type: %s", request.ProviderType), http.StatusBadRequest)
		return
	}

	log.Info().
		Str("provider_type", string(request.ProviderType)).
		Int("repository_count", len(repos)).
		Msg("Listed repositories from remote provider using PAT")

	response := &types.ListOAuthRepositoriesResponse{
		Repositories: repos,
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(response); err != nil {
		log.Error().Err(err).Msg("Failed to encode response")
	}
}

// canRedirectRepositoryUpstream reports whether the caller may change where a
// repository's stored credentials are sent.
func (s *HelixAPIServer) canRedirectRepositoryUpstream(ctx context.Context, user *types.User, repo *types.GitRepository) bool {
	// Like access grants, this decides where credentials go: never for a
	// project- or session-scoped key.
	if isAgentScopedKey(user) {
		return false
	}
	if user.ID == repo.OwnerID || user.Admin {
		return true
	}
	if repo.OrganizationID == "" {
		return false
	}
	_, err := s.authorizeOrgOwner(ctx, user, repo.OrganizationID)
	return err == nil
}
